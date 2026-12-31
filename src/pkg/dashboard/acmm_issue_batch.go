package dashboard

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/adminmcp"
	"github.com/hivecommons/hive/pkg/github"
)

// acmmRepoSlug compares a dashboard repo name or MCP slug against this hive's
// own organization. Never strip a foreign owner and silently retarget a write.
func acmmRepoSlug(org, repo string) string {
	repo = strings.TrimSpace(repo)
	if strings.Contains(repo, "/") {
		return repo
	}
	return org + "/" + repo
}

func (s *Server) acmmProjectOrg() string {
	if s.deps != nil && s.deps.Config != nil {
		return s.deps.Config.Project.Org
	}
	return ""
}

func (s *Server) respondACMMCriteria(w http.ResponseWriter, eval ACMMEvaluation, repo string) {
	type row struct {
		ID        string             `json:"id"`
		Name      string             `json:"name"`
		Level     int                `json:"level"`
		Passed    bool               `json:"passed"`
		Recommend ACMMRecommendation `json:"recommend,omitempty"`
		Reason    string             `json:"recommend_reason,omitempty"`
	}
	type repoRows struct {
		Repo     string `json:"repo"`
		Criteria []row  `json:"criteria_results"`
	}
	org := s.acmmProjectOrg()
	results := make([]repoRows, 0, len(eval.RepoResults))
	for _, result := range eval.RepoResults {
		slug := acmmRepoSlug(org, result.Repo)
		if repo != "" && !strings.EqualFold(acmmRepoSlug(org, repo), slug) {
			continue
		}
		criteria := make([]row, 0, len(result.CriteriaResults))
		for _, c := range result.CriteriaResults {
			criteria = append(criteria, row{c.ID, c.Name, c.Level, c.Passed, c.Recommend, c.RecommendReason})
		}
		results = append(results, repoRows{slug, criteria})
	}
	if repo != "" && len(results) == 0 && eval.Error == "" {
		jsonError(w, "repository is not in the ACMM evaluation", http.StatusNotFound)
		return
	}
	jsonResponse(w, map[string]any{
		"last_evaluated_at": eval.LastEvaluatedAt, "repo_results": results,
		"issue_tracker": eval.IssueTracker, "stale": eval.Stale, "stale_reason": eval.StaleReason, "error": eval.Error,
	})
}

func (s *Server) acmmManagedRepo(repo string) (string, bool) {
	org := s.acmmProjectOrg()
	if org == "" {
		return "", false
	}
	owner, name, _ := strings.Cut(acmmRepoSlug(org, repo), "/")
	if !strings.EqualFold(owner, org) || name == "" || strings.Contains(name, "/") {
		return "", false
	}
	project := s.deps.Config.Project
	repos := project.Repos
	if len(repos) == 0 && project.PrimaryRepo != "" {
		repos = []string{project.PrimaryRepo}
	}
	for _, configured := range repos {
		if strings.EqualFold(acmmRepoSlug(org, configured), org+"/"+name) {
			_, canonical, _ := strings.Cut(acmmRepoSlug(org, configured), "/")
			return canonical, true
		}
	}
	return "", false
}

func (s *Server) handleACMMIssuePreview(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	var selection adminmcp.ACMMIssueSelection
	if err := json.Unmarshal([]byte(r.URL.Query().Get("selection")), &selection); err != nil {
		jsonError(w, "invalid ACMM issue selection", http.StatusBadRequest)
		return
	}
	if err := selection.Validate(); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	repo, ok := s.acmmManagedRepo(selection.Repo)
	if !ok {
		jsonError(w, "repository is not managed by this hive", http.StatusBadRequest)
		return
	}
	target, status, err := s.acmmFilingTarget(repo, "")
	if err != nil {
		jsonError(w, err.Error(), status)
		return
	}
	eval := s.acmmEvaluation(false)
	if eval.Error != "" || eval.Stale {
		jsonError(w, "ACMM evaluation unavailable or stale: "+eval.Error+eval.StaleReason, http.StatusServiceUnavailable)
		return
	}
	// The preview's open-issue matching spends up to a few hundred REST calls
	// over the recommended criteria, so it waits out the API budget exactly
	// like the evaluation pass (#25075): a deferred preview reports the
	// reason instead of scanning. The evaluation gate above only fires when
	// the hour-long cache is expired; a fresh cache must not let the preview
	// spend the budget the evaluation just refused to.
	if reason, deferred := s.acmmBudgetDeferral(); deferred {
		jsonError(w, reason, http.StatusServiceUnavailable)
		return
	}
	for _, result := range eval.RepoResults {
		if strings.EqualFold(acmmRepoSlug(target.owner, result.Repo), target.slug()) {
			ctx, cancel := context.WithTimeout(r.Context(), acmmEvalTimeout)
			defer cancel()
			// One preview is one read-only request over one repository, so
			// every criterion's dedupe lookup shares its open-issue listing
			// instead of listing the repository once per criterion (#25075).
			ctx = github.WithIssueScanScope(ctx)
			plan, approvals := s.planACMMIssues(ctx, target, result.CriteriaResults, selection)
			plan.PreviewID = rand.Text()
			now := time.Now().UTC()
			err := acmmPreviewStore().Put(r.Context(), adminmcp.PendingConfirmation{
				ID: plan.PreviewID, Actor: requestUser(r), CreatedAt: now, ExpiresAt: now.Add(adminmcp.DefaultConfirmationTTL),
				Preview: adminmcp.WritePreview{Request: adminmcp.WriteRequest{Body: acmmApprovedBatch{
					Repo: plan.Repo, Tracker: plan.Tracker, Team: plan.Team, Items: approvals,
				}}},
			})
			if err != nil {
				jsonError(w, "could not save ACMM issue preview", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			jsonResponse(w, plan)
			return
		}
	}
	jsonError(w, "repository is not in the ACMM evaluation", http.StatusNotFound)
}

func (s *Server) planACMMIssues(ctx context.Context, target acmmFilingTarget, criteria []CriterionResult, selection adminmcp.ACMMIssueSelection) (adminmcp.ACMMIssueBatch, []acmmFilingApproval) {
	plan := adminmcp.ACMMIssueBatch{Repo: target.slug(), Tracker: target.tracker, Team: target.team,
		Items: make([]adminmcp.ACMMIssueItem, 0, len(criteria))}
	var approvals []acmmFilingApproval
	workflowsWrite := appGrantsWorkflowsWrite(ctx, s.deps.GHAppAuth)
	seen := make(map[string]bool, len(criteria))
	for _, c := range criteria {
		if !selection.AllRecommended && !slices.Contains(selection.CriterionIDs, c.ID) {
			continue
		}
		seen[c.ID] = true
		item := adminmcp.ACMMIssueItem{CriterionID: c.ID, Level: c.Level, Title: c.Name, Action: "skip"}
		switch {
		case len(selection.Levels) > 0 && !slices.Contains(selection.Levels, c.Level):
			item.Reason = "outside the selected levels"
		case c.Passed:
			item.Reason = "criterion already passes"
		case selection.AllRecommended && c.Recommend != ACMMRecommend:
			item.Reason = c.RecommendReason
			if item.Reason == "" {
				item.Reason = "criterion is not recommended"
			}
		default:
			if criterion := acmmCriterion(c.ID); criterion != nil {
				draft := s.draftACMMIssue(ctx, target, criterion, workflowsWrite)
				item.Title = draft.Title
				issue, err := s.previewACMMFiling(ctx, target, draft)
				if err != nil {
					item.Reason = fmt.Sprintf("could not check for a matching issue: %v", err)
				} else {
					item = acmmIssueOutcome(item, issue, "create")
					if item.Action != "skip" {
						approvals = append(approvals, acmmFilingApproval{criterion.ID, item.Number, draft.fingerprint()})
					}
				}
			} else {
				item.Reason = "criterion no longer exists"
			}
		}
		plan.Items = append(plan.Items, item)
	}
	for _, id := range selection.CriterionIDs {
		if !seen[id] {
			plan.Items = append(plan.Items, adminmcp.ACMMIssueItem{CriterionID: id, Action: "skip", Reason: "criterion is not in this evaluation"})
			seen[id] = true
		}
	}
	return plan, approvals
}

func (s *Server) previewACMMFiling(ctx context.Context, target acmmFilingTarget, draft acmmIssueDraft) (acmmFiledIssue, error) {
	if target.linear != nil {
		issue, err := findACMMLinearIssue(ctx, target, draft)
		if err != nil || issue == nil {
			return acmmFiledIssue{}, err
		}
		return acmmFiledIssue{number: issue.Number, url: issue.URL, identifier: issue.Identifier, reused: true}, nil
	}
	if s.deps.GHClient == nil {
		return acmmFiledIssue{}, fmt.Errorf("GitHub client not available")
	}
	issue, err := s.deps.GHClient.PreviewIssue(ctx, draft.CreateIssueRequest)
	return acmmGitHubIssueResult(issue, nil), err
}

func acmmIssueOutcome(item adminmcp.ACMMIssueItem, issue acmmFiledIssue, defaultAction string) adminmcp.ACMMIssueItem {
	item.Number, item.URL, item.Identifier = issue.number, issue.url, issue.identifier
	item.LabelsMissing = issue.labelsMissing
	switch {
	case issue.skipped != "":
		item.Action, item.Reason = "skip", issue.skipped
	case issue.reused:
		item.Action = "reuse"
	default:
		item.Action = defaultAction
	}
	return item
}

// acmmBatchTimeout is the time one confirmed batch of n issues may take. Each
// issue already runs under its own acmmEvalTimeout in fileACMMIssue, so the
// batch deadline grows with n: one shared limit made every issue after the
// first ~14 of a 22-issue batch fail (#28864). It still ends when GitHub does
// not answer, after at most n times the per-issue limit.
func acmmBatchTimeout(n int) time.Duration {
	return acmmEvalTimeout * time.Duration(max(n, 1))
}

func (s *Server) handleACMMIssueBatch(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	var req struct {
		PreviewID string `json:"preview_id"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, adminmcp.MaxRequestBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.PreviewID == "" || dec.Decode(new(any)) != io.EOF {
		jsonError(w, "expected one ACMM issue preview_id", http.StatusBadRequest)
		return
	}
	batch, err := claimACMMPreview(r.Context(), req.PreviewID, requestUser(r))
	if errors.Is(err, adminmcp.ErrConfirmationMissing) || errors.Is(err, adminmcp.ErrConfirmationActor) {
		jsonError(w, "no unexpired ACMM issue preview for this owner; preview the batch again", http.StatusConflict)
		return
	}
	if err != nil {
		jsonError(w, "could not read ACMM issue preview", http.StatusInternalServerError)
		return
	}
	repo, ok := s.acmmManagedRepo(batch.Repo)
	if !ok || !strings.EqualFold(batch.Repo, acmmRepoSlug(s.acmmProjectOrg(), repo)) {
		jsonError(w, "repository is no longer managed by this hive", http.StatusBadRequest)
		return
	}
	target, status, err := s.acmmFilingTarget(repo, "")
	if err != nil {
		jsonError(w, err.Error(), status)
		return
	}
	if batch.Tracker != target.tracker || batch.Team != target.team {
		jsonError(w, "ACMM issue tracker changed; preview the batch again", http.StatusConflict)
		return
	}
	result := adminmcp.ACMMIssueBatch{Repo: batch.Repo, Tracker: batch.Tracker, Team: batch.Team,
		Items: make([]adminmcp.ACMMIssueItem, 0, len(batch.Items))}
	ctx, cancel := context.WithTimeout(r.Context(), acmmBatchTimeout(len(batch.Items)))
	defer cancel()
	r = r.WithContext(ctx)
	for _, approval := range batch.Items {
		item := adminmcp.ACMMIssueItem{CriterionID: approval.CriterionID}
		criterion := acmmCriterion(approval.CriterionID)
		if criterion == nil {
			item.Action, item.Error = "failed", "criterion no longer exists"
			result.Items = append(result.Items, item)
			continue
		}
		item.Level = criterion.Level
		issue, err := s.fileACMMIssue(r, target, criterion, approval)
		if err != nil {
			item.Action, item.Error = "failed", err.Error()
		} else {
			item = acmmIssueOutcome(item, issue, "created")
		}
		result.Items = append(result.Items, item)
	}
	jsonResponse(w, result)
}

type acmmApprovedBatch struct {
	Repo, Tracker, Team string
	Items               []acmmFilingApproval
}

type acmmFilingApproval struct {
	CriterionID   string
	ExpectedIssue int
	Fingerprint   string
}

func acmmPreviewStore() *adminmcp.FilePendingStore {
	return adminmcp.NewFilePendingStore(adminMCPPendingPath() + ".acmm")
}

func claimACMMPreview(ctx context.Context, id, actor string) (acmmApprovedBatch, error) {
	store := acmmPreviewStore()
	pending, err := store.List(ctx)
	if err != nil {
		return acmmApprovedBatch{}, err
	}
	for _, p := range pending {
		if p.ID == id && p.Actor != actor {
			return acmmApprovedBatch{}, adminmcp.ErrConfirmationActor
		}
	}
	p, err := store.Take(ctx, id)
	if err != nil {
		return acmmApprovedBatch{}, err
	}
	if p.Actor != actor {
		return acmmApprovedBatch{}, adminmcp.ErrConfirmationActor
	}
	raw, err := json.Marshal(p.Preview.Request.Body)
	if err != nil {
		return acmmApprovedBatch{}, err
	}
	var batch acmmApprovedBatch
	err = json.Unmarshal(raw, &batch)
	return batch, err
}
