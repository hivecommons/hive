package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/intent"
	"github.com/hivecommons/hive/pkg/reviewgate"
)

// Lane names recorded on intent evaluation counters (#12362).
const (
	intentLaneMergeEligible = "merge-eligible"
)

// intentEvaluatedAuditAction is the audit-log action written once per intent
// evaluation (#12362). Observation only.
const intentEvaluatedAuditAction = "intent_evaluated"

// intentEvaluatedAuditDetail renders the audit-log detail for one counted
// evaluation: lane, tier, would-block and reason code, enforce state.
func intentEvaluatedAuditDetail(o intent.Observation) string {
	d := fmt.Sprintf("lane=%s tier=%s would_block=%t enforce=%t", o.Lane, o.Tier, o.WouldBlock, o.Enforced)
	if o.ReasonCode != "" {
		d += " reason=" + o.ReasonCode
	}
	return d
}

func writeIntentVerdicts(
	ctx context.Context,
	cfg *config.Config,
	ghClient *github.Client,
	actionable *github.ActionableResult,
	beadStores map[string]*beads.Store,
	logger *slog.Logger,
) map[string]intent.Verdict {
	verdicts := make(map[string]intent.Verdict)
	if cfg == nil || actionable == nil {
		return verdicts
	}
	_ = os.MkdirAll("/var/run/hive-metrics", 0o755)
	aiAuthor := strings.TrimSpace(cfg.EffectiveAIAuthor())
	intentCfg := intentConfigFromCfg(cfg)
	alignmentReviewer := alignmentReviewerFor(cfg, logger)
	type verdictRecord struct {
		Repo       string         `json:"repo"`
		Number     int            `json:"number"`
		Title      string         `json:"title"`
		Author     string         `json:"author"`
		Enforced   bool           `json:"enforced"`
		Verdict    intent.Verdict `json:"verdict"`
		Classify   string         `json:"classification_reason"`
		FetchError string         `json:"fetch_error,omitempty"`
	}
	records := make([]verdictRecord, 0, len(actionable.PRs.Items))
	for _, pr := range actionable.PRs.Items {
		fullRepo := fullRepoName(pr.Repo, cfg.Project.Org)
		key := fmt.Sprintf("%s/%d", fullRepo, pr.Number)
		agentPR := aiAuthor != "" && strings.EqualFold(pr.Author, aiAuthor)
		record := verdictRecord{
			Repo:     fullRepo,
			Number:   pr.Number,
			Title:    pr.Title,
			Author:   pr.Author,
			Enforced: cfg.Intent.Enforce,
		}
		if !agentPR {
			class := intent.Classify(intent.PR{Title: pr.Title, Labels: pr.Labels, Author: pr.Author, AgentAuthor: false}, intentCfg)
			verdict := intent.Evaluate(class, intent.Evidence{})
			intent.RecordEvaluation(intentLaneMergeEligible, fullRepo, pr.Number, verdict, cfg.Intent.Enforce)
			verdicts[key] = verdict
			record.Verdict = verdict
			record.Classify = class.Reason
			records = append(records, record)
			continue
		}
		// A mixed hive's forge PR gets no GitHub client, so its evidence
		// read fails closed instead of reading a same-named GitHub repo
		// (hivecommons/hive#19709).
		prClient := githubClientForRepo(cfg, ghClient, pr.Repo)
		body, files, approved, err := fetchIntentPREvidence(ctx, prClient, fullRepo, pr.Number)
		if err != nil {
			verdict := intent.Verdict{
				Tier:       intent.Tier1,
				Authorized: false,
				Reason:     "intent evidence unavailable: " + err.Error(),
				AgentPR:    true,
			}
			intent.RecordEvaluation(intentLaneMergeEligible, fullRepo, pr.Number, verdict, cfg.Intent.Enforce)
			verdicts[key] = verdict
			record.Verdict = verdict
			record.FetchError = err.Error()
			records = append(records, record)
			logIntentPREvidenceFetchFailure(logger, fullRepo, pr.Number, err)
			continue
		}
		class := intent.Classify(intent.PR{
			Title:       pr.Title,
			Body:        body,
			Labels:      pr.Labels,
			Files:       files,
			Author:      pr.Author,
			AgentAuthor: true,
		}, intentCfg)
		evidence := intent.BuildEvidenceForRepo(body, fullRepo, beadStores, approved)
		verdict := intent.Evaluate(class, evidence)
		issueTexts, issueErr := fetchIntentIssueTexts(ctx, prClient, fullRepo, body)
		if issueErr != nil {
			logger.Warn("intent alignment issue evidence fetch failed", "repo", fullRepo, "number", pr.Number, "error", issueErr)
		}
		refs := intent.LinkedIssueRefs(body, fullRepo)
		alignCtx := intent.BuildAlignmentContext(intent.PR{
			Title:       pr.Title,
			Body:        body,
			Labels:      pr.Labels,
			Files:       files,
			Author:      pr.Author,
			AgentAuthor: true,
			HeadSHA:     pr.HeadSHA,
		}, issueTexts, beadStores, refs)
		alignment := intent.EvaluateAlignment(alignCtx, class.Tier, intentCfg)
		if alignmentReviewer != nil {
			modelVerdict, err := alignmentReviewer.Review(ctx, alignCtx)
			if err != nil {
				logger.Warn("intent alignment model review failed open", "repo", fullRepo, "number", pr.Number, "error", err)
				alignment = intent.MergeAlignment(alignment, nil, err)
			} else {
				alignment = intent.MergeAlignment(alignment, &modelVerdict, nil)
			}
		}
		verdict.Alignment = &alignment
		// Record-only counter (#12362): counted after alignment so the
		// would-block reason matches what BlocksMerge would report.
		intent.RecordEvaluation(intentLaneMergeEligible, fullRepo, pr.Number, verdict, cfg.Intent.Enforce)
		verdicts[key] = verdict
		record.Verdict = verdict
		record.Classify = class.Reason
		records = append(records, record)
		if !verdict.Authorized {
			logger.Info("intent authorization denied", "repo", fullRepo, "number", pr.Number, "tier", verdict.Tier, "reason", verdict.Reason, "enforce", cfg.Intent.Enforce)
		}
		if alignment.Misaligned() {
			logger.Info("intent alignment denied", "repo", fullRepo, "number", pr.Number, "reason", alignment.Rationale, "enforce", cfg.Intent.Enforce)
			recordIntentAlignmentAdvisory(beadStores, fullRepo, pr.Number, alignment, logger)
		}
	}
	payload := map[string]any{
		"generated_at": time.Now().UTC().Format(time.RFC3339),
		"enforced":     cfg.Intent.Enforce,
		"verdicts":     records,
	}
	if data, err := json.Marshal(payload); err == nil {
		atomicWrite(intentVerdictsPath, data)
	} else {
		logger.Warn("failed to marshal intent verdicts", "error", err)
	}
	if alignmentReviewer != nil {
		stats := alignmentReviewer.CacheStats()
		logger.Info("intent alignment review cache", "hits", stats.Hits, "misses", stats.Misses, "size", stats.Size)
	}
	return verdicts
}

// alignmentReviewerState keeps one AlignmentReviewer alive across governor
// ticks so its (head SHA, intent revision) verdict cache survives between
// calls to writeIntentVerdicts (hivecommons/hive#12131). The instance is
// rebuilt only when the resolved endpoint, key, or model changes.
var alignmentReviewerState struct {
	mu       sync.Mutex
	endpoint string
	apiKey   string
	model    string
	reviewer *intent.AlignmentReviewer
}

func alignmentReviewerFor(cfg *config.Config, logger *slog.Logger) *intent.AlignmentReviewer {
	model := strings.TrimSpace(cfg.Intent.AlignmentModel)
	if model == "" {
		return nil
	}
	endpoint, apiKey, _ := cfg.Governor.ResolveReviewer()
	alignmentReviewerState.mu.Lock()
	defer alignmentReviewerState.mu.Unlock()
	st := &alignmentReviewerState
	if st.reviewer != nil && st.endpoint == endpoint && st.apiKey == apiKey && st.model == model {
		return st.reviewer
	}
	reviewer, err := intent.NewAlignmentReviewer(intent.AlignmentReviewerConfig{
		Endpoint: endpoint,
		APIKey:   apiKey,
		Model:    model,
		Logger:   logger,
	})
	if err != nil {
		logger.Warn("intent alignment reviewer disabled", "error", err)
		st.reviewer = nil
		return nil
	}
	st.endpoint, st.apiKey, st.model, st.reviewer = endpoint, apiKey, model, reviewer
	return reviewer
}

// logIntentPREvidenceFetchFailure logs an evidence-read failure. A transient
// GitHub failure (a dropped connection, timeout, rate limit or 5xx) is retried
// on the next intent evaluation, so it logs at INFO: a WARN per PR per tick
// turns one brief GitHub blip into an unclassified_error_repeated self-report
// (hivecommons/hive#23949). The verdict still fails closed. Any other failure
// says something about the repository or the App and stays a WARN.
func logIntentPREvidenceFetchFailure(logger *slog.Logger, repo string, number int, err error) {
	const msg = "intent verification evidence fetch failed"
	args := []any{"repo", repo, "number", number, "error", err}
	if github.IsRetryableError(err) || errors.Is(err, context.Canceled) {
		logger.Info(msg+"; retrying on next evaluation", args...)
		return
	}
	logger.Warn(msg, args...)
}

func fetchIntentPREvidence(ctx context.Context, ghClient *github.Client, repo string, number int) (string, []intent.ChangedFile, bool, error) {
	if ghClient == nil || ghClient.GoGitHub() == nil {
		return "", nil, false, github.ErrNoGitHubClient
	}
	owner, repoName, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || repoName == "" {
		return "", nil, false, fmt.Errorf("invalid repo %q", repo)
	}
	client := ghClient.GoGitHub()
	pr, _, err := client.PullRequests.Get(github.WithRESTCaller(ctx, "hive:intent_verdicts"), owner, repoName, number)
	if err != nil {
		return "", nil, false, fmt.Errorf("getting PR: %w", err)
	}
	files, err := automerge.ListChangedFiles(ctx, client, owner, repoName, pr)
	if err != nil {
		return "", nil, false, err
	}
	approved, err := hasMaintainerApproval(ctx, client, owner, repoName, number)
	if err != nil {
		return "", nil, false, err
	}
	return pr.GetBody(), files, approved, nil
}

func fetchIntentIssueTexts(ctx context.Context, ghClient *github.Client, defaultRepo, body string) ([]intent.TextEvidence, error) {
	if ghClient == nil || ghClient.GoGitHub() == nil {
		return nil, github.ErrNoGitHubClient
	}
	client := ghClient.GoGitHub()
	refs := intent.LinkedIssueRefs(body, defaultRepo)
	out := make([]intent.TextEvidence, 0, len(refs))
	for _, ref := range refs {
		repo := ref.Repo
		if repo == "" {
			repo = defaultRepo
		}
		owner, repoName, ok := strings.Cut(repo, "/")
		if !ok || owner == "" || repoName == "" {
			continue
		}
		issue, resp, err := client.Issues.Get(ctx, owner, repoName, ref.Number)
		if err != nil {
			// A missing or inaccessible ref (GitHub does not say which) must
			// not drop the evidence of the refs after it (#21642).
			if resp != nil && resp.Response != nil &&
				(resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone) {
				continue
			}
			return out, fmt.Errorf("getting linked issue %s#%d: %w", repo, ref.Number, err)
		}
		out = append(out, intent.TextEvidence{
			Source: fmt.Sprintf("issue %s#%d", repo, ref.Number),
			Title:  issue.GetTitle(),
			Body:   issue.GetBody(),
		})
	}
	return out, nil
}

func recordIntentAlignmentAdvisory(stores map[string]*beads.Store, repo string, number int, alignment intent.AlignmentVerdict, logger *slog.Logger) {
	store := stores["intent"]
	if store == nil {
		store = stores["quality"]
	}
	if store == nil {
		for _, candidate := range stores {
			if candidate != nil {
				store = candidate
				break
			}
		}
	}
	if store == nil {
		return
	}
	title := fmt.Sprintf("Intent alignment drift in %s#%d", repo, number)
	// "<owner>/<repo>#<n>", NOT "gh-<owner>/<repo>#<n>". The old form fused the
	// source prefix into the org when the digest built its URL, so every one of
	// these rendered a link to a github.com/gh-<owner> that does not exist
	// (#6080). The renderer strips the prefix defensively for beads already
	// written this way; this stops writing new ones.
	ref := fmt.Sprintf("%s#%d", repo, number)
	// Beads created before that change carry the prefixed form. Matching both
	// keeps this idempotent across the change: without it the first run after
	// upgrading would fail to recognise the existing bead and open a duplicate.
	legacyRef := "gh-" + ref
	for _, b := range store.List(beads.ListFilter{}) {
		if b.Type == beads.TypeAdvisory && b.Title == title &&
			(b.ExternalRef == ref || b.ExternalRef == legacyRef) &&
			b.Status != beads.StatusClosed && b.Status != beads.StatusDone {
			return
		}
	}
	b, err := store.Create(title, beads.TypeAdvisory, beads.PriorityHigh, "intent", ref)
	if err != nil {
		logger.Warn("failed to record intent alignment advisory", "repo", repo, "number", number, "error", err)
		return
	}
	_ = store.Update(b.ID, func(bead *beads.Bead) {
		bead.Notes = alignmentSummary(alignment)
	})
}

func alignmentSummary(alignment intent.AlignmentVerdict) string {
	var parts []string
	if alignment.Rationale != "" {
		parts = append(parts, alignment.Rationale)
	}
	for _, f := range alignment.DeterministicFindings {
		if f.Status == intent.AlignmentStatusMisaligned {
			parts = append(parts, f.Code+": "+f.Reason+" ("+strings.Join(f.Files, ", ")+")")
		}
	}
	if alignment.Model != nil && alignment.Model.Status == intent.AlignmentStatusMisaligned {
		parts = append(parts, "model: "+alignment.Model.Rationale)
	}
	if len(parts) == 0 {
		return "intent alignment check reported misalignment"
	}
	return strings.Join(parts, "\n")
}

func hasMaintainerApproval(ctx context.Context, client *gh.Client, owner, repo string, number int) (bool, error) {
	opts := &gh.ListOptions{PerPage: 100}
	var maintainerReviews []reviewgate.Review
	for {
		reviews, resp, err := client.PullRequests.ListReviews(ctx, owner, repo, number, opts)
		if err != nil {
			return false, fmt.Errorf("listing PR reviews: %w", err)
		}
		for _, review := range reviews {
			if !maintainerAssociation(review.GetAuthorAssociation()) {
				continue
			}
			maintainerReviews = append(maintainerReviews, reviewgate.Review{
				ID:          review.GetID(),
				Reviewer:    review.GetUser().GetLogin(),
				State:       review.GetState(),
				SubmittedAt: review.GetSubmittedAt().Time,
			})
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	// reviewgate.Standing is the standing-review rule the merge-time gate
	// uses: each maintainer's latest opinionated review by submission time.
	approved := false
	for _, rv := range reviewgate.Standing(maintainerReviews) {
		switch rv.State {
		case reviewgate.StateChangesRequested:
			return false, nil
		case reviewgate.StateApproved:
			approved = true
		}
	}
	return approved, nil
}

func maintainerAssociation(association string) bool {
	switch strings.ToUpper(strings.TrimSpace(association)) {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return true
	default:
		return false
	}
}
