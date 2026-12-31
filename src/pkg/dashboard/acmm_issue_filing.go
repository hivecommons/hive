package dashboard

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/worksource"
)

// handleACMMCreateIssue files one dashboard gap issue. The MCP batch shares
// its tracker resolution, matching, create, labels and audit implementation.
func (s *Server) handleACMMCreateIssue(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	var req ACMMIssueRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.Repo == "" || req.CriterionID == "" {
		http.Error(w, "repo and criterion_id are required", http.StatusBadRequest)
		return
	}
	criterion := acmmCriterion(req.CriterionID)
	if criterion == nil {
		http.Error(w, "unknown criterion", http.StatusBadRequest)
		return
	}
	target, status, err := s.acmmFilingTarget(req.Repo, req.Tracker)
	if err != nil {
		http.Error(w, err.Error(), status)
		return
	}
	issue, err := s.fileACMMIssue(r, target, criterion, acmmFilingApproval{})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	resp := map[string]any{"tracker": target.tracker, "issue_number": issue.number, "issue_url": issue.url, "reused": issue.reused}
	if target.linear != nil {
		resp["identifier"], resp["team"] = issue.identifier, target.team
	} else {
		resp["labels"] = issue.labels
		if len(issue.labelsMissing) > 0 {
			resp["labels_missing"] = issue.labelsMissing
		}
	}
	jsonResponse(w, resp)
}

func acmmCriterion(id string) *ACMMCriterion {
	for i := range universalCriteria {
		if universalCriteria[i].ID == id {
			return &universalCriteria[i]
		}
	}
	return nil
}

type acmmFilingTarget struct {
	cfg                        *config.Config
	owner, repo, tracker, team string
	linear                     *worksource.LinearSource
}

func (t acmmFilingTarget) slug() string { return t.owner + "/" + t.repo }

func (s *Server) acmmFilingTarget(repo, trackerOverride string) (acmmFilingTarget, int, error) {
	if s.deps == nil || s.deps.Config == nil {
		return acmmFilingTarget{}, http.StatusInternalServerError, fmt.Errorf("config not loaded")
	}
	cfg := s.deps.Config
	tracker, err := cfg.Governor.ACMM.ResolveACMMIssueTracker(trackerOverride)
	if err != nil {
		return acmmFilingTarget{}, http.StatusBadRequest, err
	}
	if cfg.Project.Org == "" {
		return acmmFilingTarget{}, http.StatusInternalServerError, fmt.Errorf("org not configured")
	}
	target := acmmFilingTarget{cfg: cfg, owner: cfg.Project.Org, repo: repo, tracker: s.acmmIssueDestination(tracker)}
	if target.tracker != acmmIssueDestinationLinear {
		return target, http.StatusOK, nil
	}
	target.linear, err = s.acmmLinearSource()
	if err != nil {
		return acmmFilingTarget{}, http.StatusInternalServerError, fmt.Errorf("Linear issue tracker not available: %w", err)
	}
	team, _ := target.linear.TeamForRepo(repo) // acmmLinearSource requires at least one team.
	target.team = team.Key
	return target, http.StatusOK, nil
}

type acmmIssueDraft struct {
	github.CreateIssueRequest
	meta github.InvocationMeta
}

func (d acmmIssueDraft) fingerprint() string {
	h := sha256.New()
	for _, value := range []string{d.Title, d.Body, strings.Join(d.Labels, ",")} {
		_, _ = fmt.Fprintf(h, "%d:%s", len(value), value)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

// appGrantsWorkflowsWrite reports whether this hive's GitHub App is known to
// hold workflows: write. A missing App or a failed probe reads as false, so the
// issue text keeps its warning when that is not known (#28864).
func appGrantsWorkflowsWrite(ctx context.Context, auth *github.AppAuth) bool {
	if auth == nil {
		return false
	}
	info, err := installationPermissionProbe(ctx, auth)
	return err == nil && info != nil && info.Granted("workflows", "write")
}

func (s *Server) draftACMMIssue(ctx context.Context, target acmmFilingTarget, criterion *ACMMCriterion, workflowsWrite bool) acmmIssueDraft {
	title, body := acmmIssueContentFor(criterion, target.cfg, target.slug(), workflowsWrite)
	personal := criterion.ID == acmmMergeQueueID && s.acmmRepoOwnedByUser(ctx, target.owner, target.repo)
	if personal {
		title, body = acmmMergeQueuePersonalIssueContent(criterion, target.repo)
	}
	if target.linear != nil {
		body += "\n\n**Repository:** `" + target.slug() + "`"
	}
	meta := github.InvocationMeta{Agent: github.AttributionAgentDashboard}
	if target.cfg.Governor.AttributionTrailerEnabled() {
		body = github.AppendTrailer(body, meta)
	}
	return acmmIssueDraft{meta: meta, CreateIssueRequest: github.CreateIssueRequest{
		Repo: target.slug(), Title: title, Body: body, Labels: acmmIssueLabels(personal),
		Origin: config.OriginSourceDashboard, ConsolidateOpen: true,
	}}
}

type acmmFiledIssue struct {
	number                   int
	url, identifier, skipped string
	labels                   []string
	// labelsMissing are the labels the issue was meant to carry but was
	// filed without (#25113): the `acmm` label when it could not be
	// created, and any label the create itself could not ensure. The
	// dashboard and the admin MCP both show it, so a gap issue that lost
	// ai-fix-requested, and so may never reach the work queue, is never
	// reported as a plain "created".
	labelsMissing []string
	reused        bool
}

func (s *Server) fileACMMIssue(r *http.Request, target acmmFilingTarget, criterion *ACMMCriterion, approval acmmFilingApproval) (acmmFiledIssue, error) {
	ctx, cancel := context.WithTimeout(r.Context(), acmmEvalTimeout)
	defer cancel()
	s.acmmIssueMu.Lock()
	defer s.acmmIssueMu.Unlock()
	if err := ctx.Err(); err != nil {
		return acmmFiledIssue{}, err
	}

	workflowsWrite := appGrantsWorkflowsWrite(ctx, s.deps.GHAppAuth)
	draft := s.draftACMMIssue(ctx, target, criterion, workflowsWrite)
	if approval.Fingerprint != "" && approval.Fingerprint != draft.fingerprint() {
		// The permission read can fail once between the preview and now. The
		// text the owner approved is the one to file, so the other answer counts
		// too.
		draft = s.draftACMMIssue(ctx, target, criterion, !workflowsWrite)
	}
	if approval.Fingerprint != "" && approval.Fingerprint != draft.fingerprint() {
		return acmmFiledIssue{}, fmt.Errorf("issue content or labels changed; preview the gap again")
	}
	var issue acmmFiledIssue
	var err error
	if target.linear != nil {
		issue, err = fileACMMLinearIssue(ctx, target, draft, approval.ExpectedIssue)
	} else {
		issue, err = s.fileACMMGitHubIssue(ctx, target, draft, approval.Fingerprint != "", approval.ExpectedIssue)
	}
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("ACMM gap issue create failed", "repo", target.slug(), "criterion", criterion.ID, "error", err)
		}
		return acmmFiledIssue{}, fmt.Errorf("failed to create issue: %w", err)
	}
	fields := []string{"repo", target.slug(), "number", strconv.Itoa(issue.number), "url", issue.url, "tracker", target.tracker, "flow", "acmm-eval"}
	if target.linear != nil {
		fields = append(fields, "identifier", issue.identifier, "team", target.team)
	}
	if issue.skipped == "" {
		// A reused issue is not a creation: audit it as such so the
		// issue-created counts never count a reuse (#25074).
		action := github.AuditActionHiveIssueCreated
		if issue.reused {
			action = github.AuditActionHiveIssueReused
		}
		s.auditFromRequest(r, action, draft.meta.AuditDetail(fields...), "")
	}
	return issue, nil
}

func (s *Server) fileACMMGitHubIssue(ctx context.Context, target acmmFilingTarget, draft acmmIssueDraft, strict bool, expectedOpenIssue int) (acmmFiledIssue, error) {
	if s.deps.GHClient == nil {
		return acmmFiledIssue{}, fmt.Errorf("GitHub client not available")
	}
	ghClient := s.deps.GHClient.GoGitHub()
	if ghClient == nil {
		return acmmFiledIssue{}, fmt.Errorf("GitHub client not initialized")
	}
	var missing []string
	if expectedOpenIssue != 0 {
		// No label writes are needed to reuse an open issue.
		draft.Labels = nil
	} else {
		_, _, err := ghClient.Issues.CreateLabel(ctx, target.owner, target.repo, &gh.Label{
			Name: gh.Ptr(acmmIssueLabelName), Description: gh.Ptr(acmmIssueLabelDesc), Color: gh.Ptr(acmmIssueLabelColor),
		})
		if err != nil && !strings.Contains(err.Error(), "already_exists") {
			// Only the label that could not be created is dropped; the
			// routing label ai-fix-requested stays so the gap still reaches
			// the work queue, and the drop is reported (#25113).
			if s.logger != nil {
				s.logger.Warn("ACMM gap issue: could not create label, filing without it", "repo", target.slug(), "label", acmmIssueLabelName, "error", err)
			}
			draft.Labels, missing = acmmDropLabel(draft.Labels, acmmIssueLabelName)
		}
	}
	draft.RequireOpenLookup = strict
	draft.ExpectedOpenIssue = expectedOpenIssue
	issue, err := s.deps.GHClient.CreateIssue(ctx, draft.CreateIssueRequest)
	if err != nil {
		return acmmFiledIssue{}, err
	}
	result := acmmGitHubIssueResult(issue, draft.Labels)
	if !issue.AlreadyExisted && !issue.RejectedTwin {
		result.labelsMissing = append(missing, issue.LabelsMissing...)
		for _, l := range issue.LabelsMissing {
			result.labels, _ = acmmDropLabel(result.labels, l)
		}
	}
	return result, nil
}

// acmmDropLabel returns labels without name, and name alone when it was
// present (nil otherwise), so a caller can report exactly what was dropped.
func acmmDropLabel(labels []string, name string) (kept, dropped []string) {
	for _, l := range labels {
		if l == name {
			dropped = []string{name}
			continue
		}
		kept = append(kept, l)
	}
	return kept, dropped
}

func acmmGitHubIssueResult(issue github.CreateIssueResult, labels []string) acmmFiledIssue {
	result := acmmFiledIssue{number: issue.Number, url: issue.URL, labels: labels, reused: issue.AlreadyExisted}
	if issue.RejectedTwin {
		result.skipped = "a matching issue was closed by a maintainer: " + issue.RejectedReason
	}
	return result
}

func fileACMMLinearIssue(ctx context.Context, target acmmFilingTarget, draft acmmIssueDraft, expectedOpenIssue int) (acmmFiledIssue, error) {
	issue, err := findACMMLinearIssue(ctx, target, draft)
	if err != nil {
		return acmmFiledIssue{}, err
	}
	if expectedOpenIssue != 0 && (issue == nil || issue.Number != expectedOpenIssue) {
		return acmmFiledIssue{}, fmt.Errorf("open issue match #%d changed; preview the gap again", expectedOpenIssue)
	}
	if issue != nil {
		return acmmFiledIssue{number: issue.Number, url: issue.URL, identifier: issue.Identifier, reused: true}, nil
	}
	issue, err = target.linear.CreateIssue(ctx, target.team, draft.Title, draft.Body)
	if err != nil {
		return acmmFiledIssue{}, err
	}
	return acmmFiledIssue{number: issue.Number, url: issue.URL, identifier: issue.Identifier}, nil
}

func findACMMLinearIssue(ctx context.Context, target acmmFilingTarget, draft acmmIssueDraft) (*worksource.LinearCreatedIssue, error) {
	return target.linear.FindOpenIssue(ctx, target.team, draft.Title, "**Repository:** `"+target.slug()+"`")
}

// acmmLinearSource binds issue reads and writes to the configured work source.
func (s *Server) acmmLinearSource() (*worksource.LinearSource, error) {
	lc := s.deps.Config.Governor.WorkSource.Linear
	if strings.TrimSpace(lc.APIKey) == "" {
		return nil, fmt.Errorf("work_source.linear.api_key not configured")
	}
	if len(lc.Teams) == 0 {
		return nil, fmt.Errorf("work_source.linear.teams is empty")
	}
	teams := make([]worksource.LinearTeamConfig, len(lc.Teams))
	for i, t := range lc.Teams {
		teams[i] = worksource.LinearTeamConfig{Key: t.Key, Repo: t.Repo}
	}
	return worksource.NewLinearSource(worksource.LinearConfig{
		APIKey: lc.APIKey, Teams: teams, BaseURL: s.acmmLinearBaseURL, Logger: s.logger,
	}, nil), nil
}
