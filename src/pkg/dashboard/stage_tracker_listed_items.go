package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/github"
)

// ShowListedItems renews rows from one repository's part of a listing that is
// still running. It does so only after a restart, while the board shows what
// the previous process listed: the first listing is published once every
// repository is read, and a row need not wait for the others
// (hivecommons/hive#28250). Only the shown status is patched, and only items
// it has; the hive's own snapshot, new items and closed ones wait for the
// listing or a webhook. It reports how many items it renewed.
func (s *Server) ShowListedItems(snaps []github.WebhookItemSnapshot) int {
	if s == nil || len(snaps) == 0 {
		return 0
	}
	s.statusMu.Lock()
	cur := s.status
	if cur == nil || cur.RestartRefresh == nil {
		s.statusMu.Unlock()
		return 0
	}
	if s.webhookPatches == nil {
		s.webhookPatches = map[string]webhookPatchEntry{}
	}
	next := *cur
	next.Repos = append([]FrontendRepo(nil), cur.Repos...)
	renewed := 0
	for i := range next.Repos {
		repo := &next.Repos[i]
		name := overviewRepoName(*repo)
		inRepo := 0
		for _, snap := range snaps {
			if !snap.Open() || !strings.EqualFold(snap.Repo, name) && !strings.EqualFold(snap.Repo, repo.Name) && !strings.EqualFold(snap.Repo, repo.Full) {
				continue
			}
			key := github.ItemPatchKey(snap.Repo, snap.Number, snap.IsPR)
			// A webhook's own reading of the item is as new, and says more.
			prev, seen := s.webhookPatches[key]
			if seen && !prev.listed && !prev.snap.UpdatedAt.Before(snap.UpdatedAt) || snapshotOlderThanListed(*repo, snap) {
				continue
			}
			if patchFrontendRepoItem(repo, snap) == 0 {
				continue
			}
			s.webhookPatches[key] = webhookPatchEntry{snap: snap, appliedAt: snap.FetchedAt, listed: true}
			inRepo++
		}
		if inRepo > 0 {
			recountRepoOpenItems(repo)
			restampSuppressedStages(repo, s.stageStoreOrShared())
			restageAcceptedTriageOwnership(repo, s.triageAcceptLabelsLive())
			restageParkedPROwnership(repo, s.prParkReasonLive())
		}
		renewed += inRepo
	}
	if renewed > 0 {
		s.status = &next
	}
	s.statusMu.Unlock()
	if renewed > 0 {
		s.invalidateStageTrackerForWebhook()
	}
	return renewed
}
