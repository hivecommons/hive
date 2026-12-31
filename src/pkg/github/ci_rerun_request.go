package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// CI re-runs on request (hivecommons/hive#27894).
//
// Re-running a workflow needs Actions write, and an operator may not want the
// hive's App to have it: a leaked App token could then start, cancel, delete
// and disable workflows. Where GitHub refuses the hive's own re-run, the hive
// asks the repository's ci-rerun-request.yml workflow instead, which holds the
// permission in its own short-lived token and re-runs one red pull request run.
// The request is a repository_dispatch, which needs only Contents write.
//
// Every re-run the hive makes goes through rerunOrRequest, after the caller's
// own write-back gate, budget and queue checks. Only when there is no way to
// make the request (no workflow, or no permission to start it), or it went
// unanswered ciRerunRequestMaxAsks times, does the caller see GitHub's refusal,
// and a person is asked. One failed read or request is not a refusal: it is
// errCIRerunRequestRetry, and a later pass tries again (hivecommons/hive#28257).

const (
	// CIRerunRequestEventType is the repository_dispatch type
	// ci-rerun-request.yml listens for.
	CIRerunRequestEventType = "hive.ci-rerun.v1"
	// ciRerunRequestWorkflow is the workflow's file name. A repository
	// without it, or with it disabled, gets no request.
	ciRerunRequestWorkflow = "ci-rerun-request.yml"
	// ciRerunRequestMaxPerRun is the workflow's own default bound
	// (HIVE_CI_RERUN_MAX): it refuses a run re-run this often already.
	ciRerunRequestMaxPerRun = 2
	// ciRerunRequestAnswerWait is how long the workflow may take to start the
	// re-run, and how long after a failed attempt the next one waits. A request
	// older than this whose run did not move was refused or lost.
	ciRerunRequestAnswerWait = 10 * time.Minute
	// ciRerunRequestMaxAsks is how often one run attempt is asked for, failed
	// requests included, before the hive gives up and a person is asked.
	ciRerunRequestMaxAsks = 3
	// ciRerunRequestWorkflowTTL is how long the answer to "does the repository
	// have the workflow" is kept.
	ciRerunRequestWorkflowTTL = time.Hour

	workflowStateActive = "active"
)

// errCIRerunRequestLimit: the run was re-run as often as the workflow allows.
var errCIRerunRequestLimit = errors.New("the run was already re-run as often as " + ciRerunRequestWorkflow + " allows")

// errCIRerunRequestRetry: the request could not be made this time, and a later
// pass tries again. It is neither a refusal nor a re-run.
var errCIRerunRequestRetry = errors.New("the re-run could not be requested from " + ciRerunRequestWorkflow + " yet")

// ciRerunRequestState is what the client remembers about requested re-runs.
// Guarded by Client.sharedCIRerunMu.
type ciRerunRequestState struct {
	enabled bool
	// refused is GitHub's last refusal of a direct re-run per "owner/repo", so
	// that each re-run does not start with a call that cannot succeed.
	refused map[string]ciRerunRequestRefusal
	// workflow is whether "owner/repo" has the workflow, active.
	workflow map[string]ciRerunWorkflowSeen
	// noWay is why the last re-run in "owner/repo" could not be asked for.
	noWay map[string]CIRerunNoWay
	// asked is the requests made for each run attempt.
	asked map[ciRerunAttempt]ciRerunAsk
	// stalled remembers recovery attempts for confirmed reporting stalls.
	stalled map[string]stalledRerun
}

// ciRerunAsk is the last request for one run attempt.
type ciRerunAsk struct {
	at    time.Time
	times int
	// sent is whether GitHub took the last request.
	sent bool
}

// ciRerunRequestRefusal is GitHub's refusal of a direct re-run, kept per
// "owner/repo" while requests are on. It is not ciRerunRefusal in
// ci_rerun_refused.go, the package-level note that a head needs only a re-run.
type ciRerunRequestRefusal struct {
	err error
	at  time.Time
}

type ciRerunWorkflowSeen struct {
	// missing is why the workflow cannot be asked, "" while it can.
	missing CIRerunNoWay
	at      time.Time
}

type ciRerunAttempt struct {
	repo    string
	run     int64
	attempt int
	// job is the one job asked for, 0 for the run's failed jobs.
	job int64
}

// SetCIRerunRequestEnabled applies auto_merge.ci_rerun.request_workflow.
func (c *Client) SetCIRerunRequestEnabled(on bool) {
	if c == nil {
		return
	}
	c.sharedCIRerunMu.Lock()
	defer c.sharedCIRerunMu.Unlock()
	c.ciRerunRequest.enabled = on
}

// RerunOrRequest is rerunOrRequest for a caller outside this package that
// makes its own re-run call.
func (c *Client) RerunOrRequest(ctx context.Context, owner, repo string, number int, run *gh.WorkflowRun, direct func() error) error {
	return c.rerunOrRequest(ctx, owner, repo, number, run, direct)
}

// rerunOrRequest re-runs run, a red run on the head of pull request number,
// through direct. Where GitHub refuses that for want of Actions write, it asks
// the repository's workflow. nil means the re-run was accepted or asked for.
// The refusal itself is returned when it could not be asked for.
func (c *Client) rerunOrRequest(ctx context.Context, owner, repo string, number int, run *gh.WorkflowRun, direct func() error) error {
	_, err := c.rerunOrRequestReport(ctx, owner, repo, number, run, direct)
	return err
}

// rerunOrRequestReport is rerunOrRequest that also reports whether the re-run
// was only asked for: the run has not started then, and may never.
func (c *Client) rerunOrRequestReport(ctx context.Context, owner, repo string, number int, run *gh.WorkflowRun, direct func() error) (bool, error) {
	return c.rerunOrRequestJobReport(ctx, owner, repo, number, run, 0, direct)
}

// rerunOrRequestJobReport is rerunOrRequestReport for one job of run (jobID
// above 0), a finished run with a job GitHub left unfinished
// (ci_reporting_recovery.go).
func (c *Client) rerunOrRequestJobReport(ctx context.Context, owner, repo string, number int, run *gh.WorkflowRun, jobID int64, direct func() error) (bool, error) {
	full := owner + "/" + repo
	refusal := c.ciRerunLastRefusal(full)
	if refusal == nil {
		err := direct()
		if !isWriteForbiddenError(err) {
			return false, err
		}
		refusal = err
	}
	requested, err := c.requestCIRerun(ctx, owner, repo, number, run, jobID)
	if err != nil {
		return false, err
	}
	if !requested {
		return false, refusal
	}
	c.sharedCIRerunMu.Lock()
	defer c.sharedCIRerunMu.Unlock()
	if _, ok := c.ciRerunRequest.refused[full]; !ok {
		if c.ciRerunRequest.refused == nil {
			c.ciRerunRequest.refused = map[string]ciRerunRequestRefusal{}
		}
		c.ciRerunRequest.refused[full] = ciRerunRequestRefusal{err: refusal, at: time.Now()}
	}
	return true, nil
}

// ciRerunLastRefusal is GitHub's refusal of a direct re-run in repo within the
// last hour, or nil. It is only kept while requests are on, so without them
// the callers' own cooldown (sharedCIRerunRefused) stays the only one.
func (c *Client) ciRerunLastRefusal(repo string) error {
	c.sharedCIRerunMu.Lock()
	defer c.sharedCIRerunMu.Unlock()
	last, ok := c.ciRerunRequest.refused[repo]
	if !ok || !c.ciRerunRequest.enabled || time.Since(last.at) >= sharedCIRerunForbiddenTTL {
		delete(c.ciRerunRequest.refused, repo)
		return nil
	}
	return last.err
}

// requestCIRerun asks repo's workflow to re-run run. It reports true when the
// request was sent, now or within ciRerunRequestAnswerWait, and false when the
// re-run cannot be asked for: requests are off, the workflow is not there,
// GitHub refused the request, or ciRerunRequestMaxAsks of them did not get the
// run going. A read or a request that failed is errCIRerunRequestRetry.
func (c *Client) requestCIRerun(ctx context.Context, owner, repo string, number int, run *gh.WorkflowRun, jobID int64) (bool, error) {
	full := owner + "/" + repo
	key := ciRerunAttempt{repo: full, run: run.GetID(), attempt: run.GetRunAttempt(), job: jobID}
	now := time.Now()
	c.sharedCIRerunMu.Lock()
	enabled := c.ciRerunRequest.enabled
	ask, asked := c.ciRerunRequest.asked[key]
	if asked && now.Sub(ask.at) >= sharedCIRerunForbiddenTTL {
		// Asked again once the repository's cooldown is over.
		ask, asked = ciRerunAsk{}, false
	}
	c.sharedCIRerunMu.Unlock()
	if !enabled {
		c.noteCIRerunNoWay(full, CIRerunNoWayRequestsOff)
		return false, nil
	}
	if number <= 0 || run.GetHeadSHA() == "" {
		return false, nil
	}
	if asked && now.Sub(ask.at) < ciRerunRequestAnswerWait {
		if !ask.sent {
			return false, errCIRerunRequestRetry
		}
		return true, nil
	}
	if ask.times >= ciRerunRequestMaxAsks {
		c.noteCIRerunNoWay(full, CIRerunNoWayUnanswered)
		return false, nil
	}
	missing, err := c.ciRerunWorkflowMissing(ctx, owner, repo)
	if err != nil {
		if isWriteForbiddenError(err) {
			return false, nil
		}
		c.noteCIRerunAsk(key, now, false)
		return false, fmt.Errorf("%w: reading the workflow in %s: %w", errCIRerunRequestRetry, full, err)
	}
	if missing != "" {
		c.noteCIRerunNoWay(full, missing)
		return false, nil
	}
	if run.GetRunAttempt() > ciRerunRequestMaxPerRun {
		return false, errCIRerunRequestLimit
	}
	payload := map[string]any{"pr": number, "head_sha": run.GetHeadSHA(), "run_id": run.GetID()}
	if jobID > 0 {
		payload["job_id"] = jobID
	}
	body := map[string]any{"event_type": CIRerunRequestEventType, "client_payload": payload}
	req, err := c.client.NewRequest(http.MethodPost, "repos/"+full+"/dispatches", body) // writeback:gated: every caller consulted WritebackAllowed(KindCIRerun) or its own gate
	if err != nil {
		return false, fmt.Errorf("asking %s in %s for a re-run: %w", ciRerunRequestWorkflow, full, err)
	}
	if _, err := c.client.Do(ctx, req, nil); err != nil {
		if isWriteForbiddenError(err) {
			c.noteCIRerunNoWay(full, CIRerunNoWayRequestRefused)
			return false, nil
		}
		c.noteCIRerunAsk(key, now, false)
		return false, fmt.Errorf("%w: %s: %w", errCIRerunRequestRetry, full, err)
	}
	c.noteCIRerunAsk(key, now, true)
	if c.logger != nil {
		c.logger.Info("CI re-run requested from the repository's workflow: the App may not re-run it",
			"repo", full, "pr", number, "run", run.GetID(), "attempt", run.GetRunAttempt(), "workflow", ciRerunRequestWorkflow)
	}
	return true, nil
}

// noteCIRerunAsk counts one request for a run attempt, sent or failed.
func (c *Client) noteCIRerunAsk(key ciRerunAttempt, now time.Time, sent bool) {
	c.sharedCIRerunMu.Lock()
	defer c.sharedCIRerunMu.Unlock()
	if c.ciRerunRequest.asked == nil {
		c.ciRerunRequest.asked = map[ciRerunAttempt]ciRerunAsk{}
	}
	for k, a := range c.ciRerunRequest.asked {
		if now.Sub(a.at) >= sharedCIRerunForbiddenTTL {
			delete(c.ciRerunRequest.asked, k)
		}
	}
	c.ciRerunRequest.asked[key] = ciRerunAsk{at: now, times: c.ciRerunRequest.asked[key].times + 1, sent: sent}
}

// noWayToRerun reports that GitHub refused a re-run in owner/repo within the
// last hour and that its workflow cannot be asked either. While the workflow
// can be asked, or that could not be read, one pull request's refusal says
// nothing about the next one.
func (c *Client) noWayToRerun(ctx context.Context, owner, repo string) bool {
	if !c.sharedCIRerunRefused(owner + "/" + repo) {
		return false
	}
	c.sharedCIRerunMu.Lock()
	enabled := c.ciRerunRequest.enabled
	c.sharedCIRerunMu.Unlock()
	if !enabled {
		c.noteCIRerunNoWay(owner+"/"+repo, CIRerunNoWayRequestsOff)
		return true
	}
	missing, err := c.ciRerunWorkflowMissing(ctx, owner, repo)
	if err != nil {
		return isWriteForbiddenError(err)
	}
	if missing != "" {
		c.noteCIRerunNoWay(owner+"/"+repo, missing)
	}
	return missing != ""
}

// noteCIRerunNoWay keeps why the re-run could not be asked for, for the row.
func (c *Client) noteCIRerunNoWay(repo string, why CIRerunNoWay) {
	c.sharedCIRerunMu.Lock()
	defer c.sharedCIRerunMu.Unlock()
	if c.ciRerunRequest.noWay == nil {
		c.ciRerunRequest.noWay = map[string]CIRerunNoWay{}
	}
	c.ciRerunRequest.noWay[repo] = why
}

func (c *Client) ciRerunNoWay(repo string) CIRerunNoWay {
	c.sharedCIRerunMu.Lock()
	defer c.sharedCIRerunMu.Unlock()
	return c.ciRerunRequest.noWay[repo]
}

// ciRerunWorkflowMissing is why repo's ci-rerun-request.yml cannot be asked: it
// is not there, or is disabled. "" means it is there and active. A read that
// fails is an error and is not remembered.
func (c *Client) ciRerunWorkflowMissing(ctx context.Context, owner, repo string) (CIRerunNoWay, error) {
	full := owner + "/" + repo
	c.sharedCIRerunMu.Lock()
	seen, ok := c.ciRerunRequest.workflow[full]
	c.sharedCIRerunMu.Unlock()
	if ok && time.Since(seen.at) < ciRerunRequestWorkflowTTL {
		return seen.missing, nil
	}
	wf, resp, err := c.client.Actions.GetWorkflowByFileName(ctx, owner, repo, ciRerunRequestWorkflow)
	if err != nil && (resp == nil || resp.StatusCode != http.StatusNotFound) {
		return "", err
	}
	missing := CIRerunNoWay("")
	switch {
	case err != nil:
		missing = CIRerunNoWayNoWorkflow
	case wf.GetState() != workflowStateActive:
		missing = CIRerunNoWayWorkflowDisabled
	}
	c.sharedCIRerunMu.Lock()
	defer c.sharedCIRerunMu.Unlock()
	if c.ciRerunRequest.workflow == nil {
		c.ciRerunRequest.workflow = map[string]ciRerunWorkflowSeen{}
	}
	c.ciRerunRequest.workflow[full] = ciRerunWorkflowSeen{missing: missing, at: time.Now()}
	return missing, nil
}

// RetryRefusedCIRerun asks once more for the re-run of a head the hive was
// refused, because a person asked for it: what the hive remembers of the
// refusal (the repository's cooldown, the requests already made, whether the
// workflow is there) is forgotten first. The run's own bounds stay.
func (c *Client) RetryRefusedCIRerun(ctx context.Context, repo string, number int, headSHA, author string, maxPerHead int) (CIShutdownRerunOutcome, error) {
	if c == nil || c.client == nil {
		return CIShutdownRerunOutcome{}, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	full := owner + "/" + name
	c.sharedCIRerunMu.Lock()
	delete(c.sharedCIRerunForbidden, full)
	delete(c.ciRerunRequest.refused, full)
	delete(c.ciRerunRequest.workflow, full)
	delete(c.ciRerunRequest.noWay, full)
	for k := range c.ciRerunRequest.asked {
		if k.repo == full {
			delete(c.ciRerunRequest.asked, k)
		}
	}
	c.sharedCIRerunMu.Unlock()
	ciHeadRerunMu.Lock()
	delete(ciHeadRerunMemos, strings.ToLower(ciShutdownRerunKey(full, number, headSHA))+"|"+ciRerunCauseNoChange.caller)
	ciHeadRerunMu.Unlock()
	return c.RerunNoChangeHead(ctx, full, number, headSHA, author, maxPerHead)
}
