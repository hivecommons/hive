package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/issueshape"
)

// The claim, close and edit_pr request kinds of the forge request relay
// (hivecommons/hive#22074): the write-half helpers handleIssue dispatches
// to. Every gate reads the item through the repo's forge adapter and fails
// closed when the adapter cannot serve the read, as the relay does
// everywhere else.

// forgeIssueKindWriteOp maps an issue-request kind to its write-surface
// operation for the kinds the GitHub issue relay gates with the lane
// allowlist (#9587, #22074). The kinds served here before the allowlist
// existed (issue, comment, label) keep their behaviour and return "".
func forgeIssueKindWriteOp(kind string) string {
	switch kind {
	case "claim":
		return github.WriteOpClaim
	case "close":
		return github.WriteOpCloseIssue
	case "edit_pr":
		return github.WriteOpEditPR
	}
	return ""
}

// forgeClaimLabel is the ownership label a claim request applies, mapped to
// the requesting lane so a materialized replica shares its lane's label, as
// the GitHub claim does (claims.KindAgent).
func forgeClaimLabel(agent string) string {
	return claims.ClaimedByLabel(claims.Claim{Holder: claims.ReplicaBase(agent), Kind: claims.KindAgent})
}

// forgeEditPRShapeError is the GitHub issue relay's edit_pr shape check
// (issue_request_edit_pr.go), over the exported issueshape helpers: a
// hopeless request is refused before authorization and never retried.
func forgeEditPRShapeError(req github.IssueRequest) string {
	if strings.TrimSpace(req.Repo) == "" || req.Number <= 0 || strings.TrimSpace(req.Agent) == "" {
		return "edit_pr request requires repo, number, and agent"
	}
	if strings.TrimSpace(req.Title) == "" && strings.TrimSpace(req.Body) == "" {
		return "edit_pr request requires a title or a body (an empty body cannot be written through the relay)"
	}
	for _, field := range []struct{ name, text string }{{"title", req.Title}, {"body", req.Body}} {
		if placeholder, ok := issueshape.UnsubstitutedTemplatePlaceholder(field.text); ok {
			return "edit_pr request " + field.name + " contains unsubstituted template placeholder " + strconv.Quote(placeholder)
		}
	}
	if strings.Contains(req.Title, "\n") {
		return "edit_pr request title must be a single line"
	}
	if issueshape.BodyHasMisEscapedNewlines(req.Body) {
		return "edit_pr request body contains literal newline escape sequences; use real newlines or --body-file"
	}
	return ""
}

// forgeIssueView reads one issue (or the issue side of a change request)
// through the repo's forge read adapter, for the claim and close gates. It
// fails closed: an adapter that cannot read an issue refuses the request
// rather than letting a gate run on no data, and a read that answers another
// number than the one asked for is an error, not evidence.
func (r *forgeRequestRelay) forgeIssueView(ctx context.Context, cfg *config.Config, repo string, number int) (forge.ReadAPI, forge.IssueView, error) {
	api, err := forgeReadAPIForRepo(cfg, repo)
	if err != nil {
		return nil, forge.IssueView{}, err
	}
	view, err := api.IssueView(ctx, repo, number)
	if err != nil {
		return nil, forge.IssueView{}, err
	}
	if view.Number != number {
		return nil, forge.IssueView{}, fmt.Errorf("the forge answered issue %d for %s#%d", view.Number, repo, number)
	}
	return api, view, nil
}

// forgeClaimRefusal is the claim-target gate over one forge issue read
// (#22074): the label policy of github.IssueAssignLabelGate (needs-human, the
// hold family, blocked, parked, never-claim), the pull-request and closed
// states, the filed-for-help marker naming the requesting lane, and a
// claimed-by label another lane or a person holds.
func forgeClaimRefusal(cfg *config.Config, agent, ownLabel string, view forge.IssueView) string {
	if view.IsPull {
		return github.ClaimBlockReasonPullRequest
	}
	if !strings.EqualFold(strings.TrimSpace(view.State), "open") {
		return github.ClaimBlockReasonIssueClosed
	}
	gate := github.IssueAssignLabelGate(view.Labels, view.Body, holdLabelsForConfig(cfg), cfg.Governor.Claims.EffectiveNeverClaimLabels(), cfg.Project.IssueFilter.NeedsDecisionLabel())
	if gate.Reason != "" {
		return gate.Reason
	}
	if filedBy := github.ParseFiledForHelpMarker(view.Body); filedBy != "" && strings.EqualFold(claims.ReplicaBase(filedBy), claims.ReplicaBase(agent)) {
		return github.ClaimBlockReasonFiledForHelpPrefix + filedBy + "; it was filed without --claim, so it is open for others - leave it to them unless a maintainer removes the filed-for-help marker"
	}
	for _, l := range view.Labels {
		if !claims.IsClaimedByLabel(l) {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(l), ownLabel) {
			// The requesting lane's own claim: applying it again is the
			// idempotent re-claim the GitHub path allows a replica.
			continue
		}
		holder := claims.ClaimedByLabelLogin(l)
		if strings.EqualFold(strings.TrimSpace(l), claims.ClaimedByHumanLabel) {
			return claims.HumanClaimReason("human claim label", holder)
		}
		if holder == "" {
			holder = "another worker"
		}
		return "issue is already claimed by " + holder + "; back off and pick other work"
	}
	return ""
}

// forgeAuthorIsHive reports whether login is one of the hive's own forge
// identities: the configured forge user (project.ai_author or the effective
// author), the forgejo.login binding, the GitHub App bot login, or a lane's
// commit identity. It stands in for GitHub's "the author is a Bot" signal in
// the reporter-confirmation gate.
func forgeAuthorIsHive(cfg *config.Config, login string) bool {
	login = strings.TrimSpace(login)
	if login == "" {
		return false
	}
	ids := forgeHiveCommitIdentities(cfg)
	if cfg.Forgejo.Login != "" {
		ids.Logins = append(ids.Logins, cfg.Forgejo.Login)
	}
	return slices.ContainsFunc(ids.Logins, func(l string) bool { return strings.EqualFold(strings.TrimSpace(l), login) })
}

// askReporterOnce posts the reporter-confirmation request the close gate
// leaves behind when it refuses a close, once: an earlier ask is recognised
// by its marker in the item's comments and is not repeated. A failed comment
// listing fails open, as on GitHub - a duplicate ask is a smaller harm than
// closing with no explanation - and the label is ensured either way.
func (r *forgeRequestRelay) askReporterOnce(ctx context.Context, w forgeRelayWriter, api forge.ReadAPI, req github.IssueRequest, view forge.IssueView) error {
	asked := false
	if comments, cerr := api.IssueComments(ctx, req.Repo, req.Number); cerr == nil {
		for _, c := range comments {
			if strings.Contains(c.Body, github.ReporterConfirmationRequestMarker()) {
				asked = true
				break
			}
		}
	} else {
		r.logger.Warn("forge request relay: could not read the comments before asking the reporter; asking anyway",
			"repo", req.Repo, "number", req.Number, "error", cerr.Error())
	}
	if !asked {
		if cerr := w.CreateIssueComment(ctx, req.Repo, req.Number, github.ReporterConfirmationRequestCommentFor(view.Author)); cerr != nil { // writeback:solicited the agent's own close request
			return fmt.Errorf("posting the reporter-confirmation request: %w", cerr)
		}
	}
	if lerr := w.AddLabels(ctx, req.Repo, req.Number, []string{github.NeedsReporterConfirmationLabel()}); lerr != nil { // writeback:solicited the agent's own close request
		return fmt.Errorf("labeling the reporter-confirmation request: %w", lerr)
	}
	return nil
}
