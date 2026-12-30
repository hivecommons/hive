package dashboard

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Who put needs-human on a row (hivecommons/hive#28265). The label says only
// that a person is wanted. The row names who wants one, and a park of the loop
// guard's ends with the head it was about.

// needsHumanMark is who added the needs-human a row wears.
type needsHumanMark struct {
	// By is the person's login, "" when the hive added it.
	By string
	// Head is the commit the loop guard asked about, "" for any other mark.
	Head string
}

// needsHumanMarkReadsPerSweep bounds the timeline reads of one sweep. A mark is
// read once and kept while the label is on.
const needsHumanMarkReadsPerSweep = 5

// needsHumanMarkBooks is who added needs-human, per stage-record key, keyed by
// server so that Server needs no new field (its line numbers are cited by the
// API reference). One hive runs one.
var needsHumanMarkBooks sync.Map

func (s *Server) needsHumanMarks() *sync.Map {
	v, _ := needsHumanMarkBooks.LoadOrStore(s, &sync.Map{})
	return v.(*sync.Map)
}

// readNeedsHumanMarks reads who added needs-human to the rows that wear it and
// forgets the mark of a row that lost the label. A failed read is made again by
// the next sweep.
func (s *Server) readNeedsHumanMarks(ctx context.Context, items []StageTrackerItem, store *stagelabels.Store) {
	reads := 0
	for _, it := range items {
		key := stagelabels.Key(s.canonicalLaneRepo(it.Repo), it.Number)
		if !escalation.HasNeedsHumanLabel(it.Labels) {
			s.needsHumanMarks().Delete(key)
			continue
		}
		if _, known := s.needsHumanMarks().Load(key); known || reads >= needsHumanMarkReadsPerSweep || ctx.Err() != nil {
			continue
		}
		reads++
		events, err := s.deps.GHClient.IssueTimelineSince(ctx, it.Repo, it.Number, time.Time{})
		if err != nil {
			s.logger.Debug("needs-human: reading who added the label failed", "repo", it.Repo, "number", it.Number, "error", err)
			continue
		}
		rec, _ := store.Get(key)
		if mark, ok := needsHumanMarkOf(events, strings.TrimSpace(s.deps.GHClient.AppBotLogin()), rec); ok {
			s.needsHumanMarks().Store(key, mark)
		}
	}
}

// needsHumanMarkOf reads the mark off the newest labeling. It is the loop
// guard's only where the hive's App added it when the stall ledger says the
// guard did (stallFallbackLabelSkew): an agent's request reaches GitHub under
// the same account.
func needsHumanMarkOf(events []ghpkg.IssueEvent, appLogin string, rec stagelabels.Record) (needsHumanMark, bool) {
	var newest ghpkg.IssueEvent
	for _, e := range events {
		if e.Event == "labeled" && strings.EqualFold(e.Label, config.DefaultNeedsHumanLabel) && !e.At.Before(newest.At) {
			newest = e
		}
	}
	if newest.At.IsZero() {
		return needsHumanMark{}, false
	}
	if !newest.ActorIsBot {
		return needsHumanMark{By: newest.Actor}, newest.Actor != ""
	}
	guard := rec.StallAction == stagelabels.StallActionNeedsHuman && rec.StallReason == simpleUnmovedReason &&
		sameHiveLogin(newest.Actor, appLogin) && newest.At.Sub(rec.StallAt).Abs() <= stallFallbackLabelSkew
	if guard {
		return needsHumanMark{Head: rec.StallHead}, true
	}
	return needsHumanMark{}, true
}

// stageTrackerSetNeedsHumanMark puts the known mark on a row that wears the
// label. A row whose mark is not read yet carries none.
func (s *Server) stageTrackerSetNeedsHumanMark(it *StageTrackerItem) {
	if !escalation.HasNeedsHumanLabel(it.Labels) {
		return
	}
	if v, ok := s.needsHumanMarks().Load(stagelabels.Key(s.canonicalLaneRepo(it.Repo), it.Number)); ok {
		mark := v.(needsHumanMark)
		it.needsHumanMark = &mark
	}
}

// guardParkOfOldHead reports a pull request the loop guard parked on a commit
// that is no longer its head. Its question is about work that is gone, so it is
// not asked while the new head is fixed, checked or reviewed. A question of
// somebody else's on the row is untouched.
func (it StageTrackerItem) guardParkOfOldHead() bool {
	m := it.needsHumanMark
	return it.Kind == "pr" && m != nil && m.Head != "" && it.Head != "" && !strings.EqualFold(m.Head, it.Head)
}

// needsHumanMarkWhy is the row's line about the label: who added it.
func needsHumanMarkWhy(it StageTrackerItem) string {
	switch m := it.needsHumanMark; {
	case stageTrackerHasLabel(it.Labels, ownershipLabelReviewerHandoff):
		return simpleWhyHandedOff
	case m == nil:
		return simpleWhyNeedsHuman
	case m.Head != "":
		return simpleWhyGuardMarked
	case m.By != "":
		return m.By + simpleWhyMarkedTail
	}
	return simpleWhyHiveMarked
}
