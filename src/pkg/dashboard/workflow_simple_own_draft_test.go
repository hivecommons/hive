package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The hive's own stale draft is offered to workers; anybody else's draft, and
// a draft that still moves, is not (hivecommons/hive#27329).
func TestSimpleWorkflowOffersTheHivesOwnStaleDraft(t *testing.T) {
	s, _ := hiveReworkTestServer(t, nil)
	simpleMode(s, true)
	const number = 26990
	draft := func(quiet time.Duration, edit func(*StageTrackerItem)) StageTrackerItem {
		at := time.Now().Add(-quiet)
		it := StageTrackerItem{Kind: "pr", Repo: oneFixerRepo, Number: number, Head: "ddd", Author: hiveReworkBot, AuthorKind: authorKindHive,
			Modifiers: []string{modDraft}, UpdatedAt: &at}
		if edit != nil {
			edit(&it)
		}
		return it
	}
	verdict := func(it StageTrackerItem) authorOwnedLaneVerdict {
		return s.authorOwnedReworkLaneVerdict(it, "scanner", s.stageTrackerPresence(), s.clankerLaneClaims())
	}
	stale := 4 * 24 * time.Hour

	if v := verdict(draft(stale, nil)); !v.admitted || !v.finishDraft {
		t.Fatalf("the hive's own draft, untouched for 4 days: %+v, want it offered as a draft to finish", v)
	}
	// A draft under a person's login is that author's, an owner's included: it
	// waits for its author and follows the takeover clock every contributor's
	// pull request does; no worker is offered it for resting
	// (hivecommons/hive#27691).
	if v := verdict(draft(stale, func(it *StageTrackerItem) { it.Author, it.AuthorKind = laneReworkAuthor, authorKindHuman })); !v.skip {
		t.Fatalf("a draft under an owner's account, untouched for 4 days: %+v, want it left to its author", v)
	}
	if v := verdict(draft(10*time.Minute, nil)); !v.skip {
		t.Fatalf("a draft that moved 10 minutes ago: %+v, want it left alone", v)
	}
	if v := verdict(draft(stale, func(it *StageTrackerItem) { it.Author, it.AuthorKind = "stranger", authorKindClanker })); !v.skip {
		t.Fatalf("a contributor's stale draft: %+v, want it left to the adoption clock", v)
	}
	if v := verdict(draft(stale, func(it *StageTrackerItem) { it.Modifiers = append(it.Modifiers, modHold) })); v.admitted || v.withheldReason != contributorAdmissionReasonHeld {
		t.Fatalf("a held draft: %+v, want it withheld as held", v)
	}
	if v := verdict(draft(stale, func(it *StageTrackerItem) {
		it.CIActivity = &StageTrackerActivity{Head: "ddd", State: "passing", ChecksTotal: 2}
	})); !v.admitted {
		t.Fatalf("a green stale draft: %+v, want it offered (nobody reviews a draft)", v)
	}

	t.Run("the idle limit is a setting", func(t *testing.T) {
		s.deps.Config.Hub.PRWaitOwnDraftIdle = "200h"
		if v := verdict(draft(stale, nil)); !v.skip {
			t.Fatalf("idle limit 200h, draft quiet for 96h: %+v, want it left alone", v)
		}
		s.deps.Config.Hub.PRWaitOwnDraftIdle = config.PRWaitOff
		if v := verdict(draft(stale, nil)); !v.skip {
			t.Fatalf("offer switched off: %+v, want it left alone", v)
		}
		s.deps.Config.Hub.PRWaitOwnDraftIdle = ""
	})

	t.Run("detailed mode offers the hive's own stale draft", func(t *testing.T) {
		simpleMode(s, false)
		defer simpleMode(s, true)
		if v := verdict(draft(stale, nil)); !v.admitted || !v.finishDraft {
			t.Fatalf("detailed mode: %+v, want it offered as a draft to finish", v)
		}
		// The hive-authored rework lane is what carries the draft there
		// (issue #29304): with it off, detailed mode keeps drafts off the
		// lane again.
		laneOff := false
		s.deps.Config.Contribute.HiveAuthoredRework = &laneOff
		defer func() {
			s.deps.Config.Contribute.HiveAuthoredRework = nil
		}()
		if v := verdict(draft(stale, nil)); v.admitted {
			t.Fatalf("detailed mode with the rework lane off: %+v, want no offer", v)
		}
	})

	t.Run("a worker's turn restarts the clock, and the turns are bounded", func(t *testing.T) {
		repo := s.canonicalLaneRepo(oneFixerRepo)
		s.ownDraftTurns().book(repo, number, "ddd", time.Now())
		if v := verdict(draft(stale, nil)); !v.skip {
			t.Fatalf("a worker took it a moment ago: %+v, want it rested for the idle limit again", v)
		}
		for i := 1; i < config.SimpleWorkflowMaxUnmovedTurns; i++ {
			s.ownDraftTurns().book(repo, number, "ddd", time.Now().Add(-time.Hour))
		}
		v := verdict(draft(stale, nil))
		if v.admitted || v.withheldReason != completionVerdictNeedsDecision || !strings.Contains(v.detail, "worker turns ended here") {
			t.Fatalf("after %d turns on one head: %+v, want the owner asked", config.SimpleWorkflowMaxUnmovedTurns, v)
		}
		if v := verdict(draft(stale, func(it *StageTrackerItem) { it.Head = "eee" })); !v.admitted {
			t.Fatalf("a new head: %+v, want the count started over", v)
		}
	})
}

// The lane's row says what the job is.
func TestFinishDraftTitleLeadsWithTheAsk(t *testing.T) {
	got := finishDraftTitle("docs: update the install page")
	if !strings.HasPrefix(got, "Finish this draft:") || !strings.Contains(got, "mark it ready for review") || !strings.Contains(got, "close it") || !strings.HasSuffix(got, "docs: update the install page") {
		t.Fatalf("title = %q", got)
	}
}

// Nothing to change and every check green: the row says it goes to review and
// the hive moves it, never "waiting for a person" (hivecommons/hive#27277).
func TestNothingToChangeGreenCaptionNamesReview(t *testing.T) {
	s := noWorkLaneTestServer(t)
	pr := ghpkg.PullRequest{Number: 25724, Author: "clubanderson", HeadSHA: "aaa", CIStatus: "success"}
	listPR(s, pr)
	if !s.clankerLaneClaims().recordNoWork("hivecommons/hive", 25724, clankerLaneNoWork{HeadSHA: "aaa", Outcome: clankerLaneOutcomeNoWorkNeeded, Reason: "the label is already gone"}) {
		t.Fatal("record refused")
	}
	it := realBlockerRow(t, s, pr, stagelabels.ReturnedToContributor, "changes-requested")
	if !strings.HasPrefix(it.Caption, "Nothing to change at this head") || !strings.Contains(it.Caption, noChangeWaitReview) || strings.Contains(it.Caption, "a person") {
		t.Fatalf("caption = %q", it.Caption)
	}
	if it.Actor != "the hive" || it.StageActor == nil || it.StageActor.Kind != StageActorHive {
		t.Fatalf("next mover = %q %+v, want the hive", it.Actor, it.StageActor)
	}
	// A missing sign-off is not answered by green checks (hivecommons/hive#29175).
	if it = realBlockerRow(t, s, pr, stagelabels.ReturnedToContributor, stagelabels.LaneReasonDCOMissing); strings.Contains(it.Caption, noChangeWaitReview) {
		t.Fatalf("caption over a missing sign-off = %q", it.Caption)
	}
}
