package dashboard

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// RepoHoldForge is the item-label surface needed for operator hold changes.
type RepoHoldForge interface {
	AddLabels(context.Context, string, int, []string) error
	RemoveLabel(context.Context, string, int, string) error
	ItemLabels(context.Context, string, int) ([]string, error)
}

func (s *Server) repoHoldForgeKind(repo string) string {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return config.ForgeGitHub
	}
	return s.deps.Config.ForgeKindForRepo(repo)
}

func (s *Server) handleForgeRepoItemHold(w http.ResponseWriter, r *http.Request, repo string, number int, body repoHoldRequest) {
	kind := s.repoHoldForgeKind(repo)
	var f RepoHoldForge
	if s.deps.RepoHoldForge != nil {
		f = s.deps.RepoHoldForge(repo)
	}
	if f == nil {
		jsonError(w, kind+" hold client not configured", repoHoldDependencyStatus)
		return
	}
	ctx := r.Context()
	canonical := s.canonicalHoldLabel()
	fail := func(step string, err error) {
		if s.logger != nil {
			s.logger.Warn("repo item hold: forge operation failed", "forge", kind, "step", step, "repo", repo, "number", number, "error", err)
		}
		jsonError(w, kind+" "+step+" failed: "+err.Error(), repoHoldDependencyStatus)
	}
	var removed []string
	if body.Held {
		if err := f.AddLabels(ctx, repo, number, []string{canonical}); err != nil { // writeback:solicited verified owner placed a hold on this item
			fail("add hold label", err)
			return
		}
		s.auditFromRequest(r, "repo_item_hold_add", auditDetail("repo", repo, "number", strconv.Itoa(number), "label", canonical), "")
	} else {
		labels, err := f.ItemLabels(ctx, repo, number)
		if err != nil {
			fail("read labels", err)
			return
		}
		removed = holdCausingLabels(labels, canonical)
		for _, label := range removed {
			if err := f.RemoveLabel(ctx, repo, number, label); err != nil { // writeback:solicited verified owner released the hold on this item
				fail("remove hold label", err)
				return
			}
		}
		s.auditFromRequest(r, "repo_item_hold_remove", auditDetail("repo", repo, "number", strconv.Itoa(number), "labels", strings.Join(removed, ",")), "")
	}
	itemType := strings.ToLower(strings.TrimSpace(body.Type))
	if itemType != "pr" {
		itemType = "issue"
	}
	seq := s.applyRepoHoldToStatus(repo, number, itemType, body.Held, canonical, removed)
	result := repoHoldResult(repo, number, itemType, body.Held, canonical, removed)
	if !body.Held && len(removed) == 0 && itemType == rowActionTargetIssue {
		if it, ok := s.stageTrackerItemFor(repo, number); ok {
			if pr := repoHoldCoveringPR(it); pr > 0 {
				result = repoHoldElsewhereResult(repo, number, pr)
			}
		}
	}
	jsonResponse(w, repoHoldResponse{OK: true, Repo: repo, Number: number, Held: body.Held, HoldLabel: canonical, Removed: removed, MinStatusSeq: seq, Result: result})
}
