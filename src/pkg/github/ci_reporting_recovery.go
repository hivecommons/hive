package github

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/writeback"
)

// A confirmed CI reporting stall (ci_reporting.go) is a job that finished
// while GitHub still shows its check unfinished. Nothing finishes it but a
// re-run of that job, so the hive asks for one (hivecommons/hive#29015). The
// check stays unfinished, and so never green, until the new attempt reports.
// A person is asked only when that one re-run cannot be made or did not help.

// The values of CIReportingObservation.Recovery on a confirmed stall.
const (
	// CIReportingRecoveryOwner: a person re-runs the job.
	CIReportingRecoveryOwner = "owner-action-required"
	// CIReportingRecoveryHiveRerun: the hive's one re-run of the job is
	// requested, or its ask is still being pursued on a later pass (a failed
	// ask inside the cap, a retrying request).
	CIReportingRecoveryHiveRerun = "hive-rerun"
)

// stalledRerunKeptFor is how long a head's re-run is remembered. A restart
// forgets it; the run's own attempt count (auto_merge.ci_rerun.max_per_head,
// the maxPerHead argument) still bounds what follows.
const stalledRerunKeptFor = 24 * time.Hour

type stalledRerun struct {
	at      time.Time
	run     int64
	attempt int
	// sent: GitHub took the re-run or the request for it. given: it never
	// will, and a person is asked.
	sent, given bool
	failures    int
}

// RerunStalledCheck asks for one re-run of the job behind stall, a confirmed
// reporting stall on pr's current head, and returns the observation's new
// Recovery. maxPerHead is auto_merge.ci_rerun.max_per_head: the run is not
// re-run once it has had that many attempts (zero or less falls back to the
// default bound). One job is asked for once per head: a re-run that leaves it
// stalled, or does not start within ciRerunRequestAnswerWait, is a person's.
// The direct re-run is no looser than ci-rerun-request.yml: only a finished
// pull_request run that concluded success or failure, and only the job of that
// run and attempt GitHub still shows unfinished with a conclusion, so a run a
// person cancelled and a push run are never re-run.
func (c *Client) RerunStalledCheck(ctx context.Context, pr PullRequest, stall CIReportingObservation, maxPerHead int) string {
	if maxPerHead <= 0 {
		maxPerHead = ciRerunRequestMaxPerRun
	}
	if c == nil || c.client == nil || stall.State != "stalled" || stall.JobID <= 0 || stall.RunID <= 0 ||
		pr.HeadSHA == "" || !strings.EqualFold(stall.HeadSHA, pr.HeadSHA) {
		return CIReportingRecoveryOwner
	}
	owner, name := c.splitRepo(pr.Repo)
	repo := owner + "/" + name
	key := ciReportingStallKey(repo, pr.Number, pr.HeadSHA) + ":" + stall.Check
	now := time.Now()

	c.sharedCIRerunMu.Lock()
	for k, r := range c.ciRerunRequest.stalled {
		if now.Sub(r.at) >= stalledRerunKeptFor {
			delete(c.ciRerunRequest.stalled, k)
		}
	}
	memo := c.ciRerunRequest.stalled[key]
	c.sharedCIRerunMu.Unlock()
	switch {
	case memo.given:
		return CIReportingRecoveryOwner
	case memo.sent:
		if memo.run == stall.RunID && memo.attempt == stall.Attempt && now.Sub(memo.at) < ciRerunRequestAnswerWait {
			return CIReportingRecoveryHiveRerun
		}
		return CIReportingRecoveryOwner
	}

	keep := func(r stalledRerun) {
		r.at, r.run, r.attempt = now, stall.RunID, stall.Attempt
		c.sharedCIRerunMu.Lock()
		defer c.sharedCIRerunMu.Unlock()
		if c.ciRerunRequest.stalled == nil {
			c.ciRerunRequest.stalled = make(map[string]stalledRerun)
		}
		c.ciRerunRequest.stalled[key] = r
	}
	giveUp := func(why string, err error) string {
		keep(stalledRerun{given: true})
		c.logger.Warn("stalled check: the hive cannot re-run the job; a person is asked",
			"repo", repo, "pr", pr.Number, "check", stall.Check, "job", stall.JobID, "reason", why, "error", err)
		return CIReportingRecoveryOwner
	}
	failed := func(err error) string {
		if memo.failures+1 >= ciRerunRequestMaxAsks {
			return giveUp("failed repeatedly", err)
		}
		keep(stalledRerun{failures: memo.failures + 1})
		return CIReportingRecoveryHiveRerun
	}

	if _, carried := c.CarriedIn(repo, pr.Number, pr.HeadSHA); carried {
		return CIReportingRecoveryOwner
	}
	preview := fmt.Sprintf("re-run the stalled job %d on %s#%d at %s", stall.JobID, repo, pr.Number, shortSHA(pr.HeadSHA))
	if d := c.WritebackAllowed(repo, c.WritebackItemForPR(pr), writeback.KindCIRerun, preview); !d.Allowed {
		if writeback.IsContentReason(d.Reason) {
			// The gate is pacing writes: a later pass, a bounded number.
			return failed(errors.New(d.Reason))
		}
		// Not remembered: the gate is read again on the next pass.
		return CIReportingRecoveryOwner
	}
	if c.noWayToRerun(ctx, owner, name) {
		return CIReportingRecoveryOwner
	}
	if saturated, _ := c.rerunQueueSaturated(ctx, owner, name); saturated {
		// The runner queue is saturated: nothing was asked, and nothing is
		// remembered, so the recorded ask (a person's) stands — the row must
		// not claim a re-run the hive did not make — and a later pass can
		// still ask once the queue drains.
		return CIReportingRecoveryOwner
	}
	ctx = WithRESTCaller(ctx, "hive:stalled_check_rerun")
	run, _, err := c.client.Actions.GetWorkflowRunByID(ctx, owner, name, stall.RunID)
	if err != nil {
		return failed(err)
	}
	if run.GetHeadSHA() != pr.HeadSHA || run.GetStatus() != "completed" || run.GetRunAttempt() != stall.Attempt {
		// Somebody else moved the run; the next observation says what it is.
		// Nothing was asked, and nothing is remembered, so the recorded ask
		// (a person's) stands: the row must not claim a re-run the hive did
		// not make.
		return CIReportingRecoveryOwner
	}
	if run.GetEvent() != "pull_request" || (run.GetConclusion() != "success" && run.GetConclusion() != "failure") {
		// The workflow's job_id case takes only a finished pull_request run
		// that concluded success or failure; the direct re-run is no looser,
		// so a person's cancel stands and a push run is never re-run here.
		// Nothing was asked, and nothing is remembered, so the recorded ask
		// (a person's) stands.
		return CIReportingRecoveryOwner
	}
	if run.GetRunAttempt() > maxPerHead {
		return giveUp("run already re-run as often as allowed", nil)
	}
	job, _, err := c.client.Actions.GetWorkflowJobByID(ctx, owner, name, stall.JobID)
	if err != nil {
		return failed(err)
	}
	if job.GetRunID() != stall.RunID || job.GetRunAttempt() != int64(stall.Attempt) ||
		job.GetStatus() == "completed" || job.GetConclusion() == "" {
		// Not the job the workflow would re-run: one that finished, has no
		// conclusion yet, or belongs to another run or attempt. Nothing was
		// asked, and nothing is remembered, so the recorded ask (a person's)
		// stands — the row must not claim a re-run the hive did not make.
		return CIReportingRecoveryOwner
	}
	_, err = c.rerunOrRequestJobReport(ctx, owner, name, pr.Number, run, stall.JobID, func() error {
		_, err := c.client.Actions.RerunJobByID(ctx, owner, name, stall.JobID) // writeback:gated: WritebackAllowed(KindCIRerun) consulted above
		return err
	})
	switch {
	case errors.Is(err, errCIRerunRequestRetry):
		// requestCIRerun bounds its own attempts.
		return CIReportingRecoveryHiveRerun
	case isWriteForbiddenError(err):
		c.markSharedCIRerunForbidden(repo)
		return giveUp("re-run forbidden", err)
	case err != nil:
		return failed(err)
	}
	keep(stalledRerun{sent: true})
	c.logger.Info("stalled check: asked for one re-run of the job",
		"repo", repo, "pr", pr.Number, "check", stall.Check, "run", stall.RunID, "job", stall.JobID)
	return CIReportingRecoveryHiveRerun
}
