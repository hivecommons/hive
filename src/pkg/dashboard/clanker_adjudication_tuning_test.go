package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/adjudication"
	"github.com/hivecommons/hive/pkg/forge"
)

// Self-tuning (hivecommons/hive#28821): where people often decide otherwise
// on items of a kind, the hive records "needs the owner" in place of the
// adjudicator's guess; where they agree it hedges less. It runs only while
// adjudicator_self_tuning (under hub) is on, and never changes the fact check, what
// always needs the owner, or shadow mode.

// tuningServer is the recommendation test server with the claim ledger, and
// so the track record, pointed at a directory of this test's own.
func tuningServer(t *testing.T, mode string) (*Server, *recWorld) {
	t.Helper()
	setClankerLaneClaimsPathOverride(filepath.Join(t.TempDir(), "claims.json"))
	t.Cleanup(func() { setClankerLaneClaimsPathOverride("") })
	s, world := recServer(t)
	s.deps.Config.Hub.AdjudicatorSelfTuning = mode
	return s, world
}

// tuningSeed sets a kind's stance the way a board build would: counted cases
// in the track record, then one tuning pass. agreed says whether the trusted
// decider went along with every recommendation.
func tuningSeed(t *testing.T, s *Server, world *recWorld, n int, agreed bool) adjudication.Kind {
	t.Helper()
	kind := adjudicationKind(adjudication.Record{Type: adjudication.TypeChange, Repo: adjTestRepo}, world.row, world.change, true)
	track := s.adjudicatorTrack()
	if track == nil {
		t.Fatal("no track record")
	}
	now := time.Now().UTC()
	means := adjudication.SendBack
	if agreed {
		means = adjudication.Approve
	}
	for i := range n {
		id := strconv.Itoa(1000 + i)
		// Each item its own author, so the per-author cap counts them all.
		rec := adjudication.Record{Repo: kind.Repo, ID: id, Type: kind.Type, Recommendation: adjudication.Approve,
			Revision: "r" + id, Author: "author-" + id, At: now}
		if err := track.Recommended(rec, kind); err != nil {
			t.Fatal(err)
		}
		if err := track.Decided(kind.Repo, id, adjudication.Outcome{By: "sam", Decision: "x", Means: means, At: now}); err != nil {
			t.Fatal(err)
		}
	}
	if steps := track.Tune(now, adjudication.TuningOn, func(string, string) bool { return true }); len(steps) != 1 {
		t.Fatalf("seed steps = %+v, want one", steps)
	}
	return kind
}

// An issue's author is read for the kind like a change's
// (hivecommons/hive#28821): the untrusted-author exclusion from tuning held
// only for changes before, because the kind returned before an issue's author
// was classified and the facts never read an issue author's trust. The merge
// lanes' own trust rule answers for the issue's author the way it answers for
// a change's.
func TestRecommendationTuningCountsIssueAuthorTrust(t *testing.T) {
	s, world := tuningServer(t, "observe")
	world.row = recAsking("issue")
	world.row.Author = "eve"
	facts, _ := s.recommendationFacts(context.Background(), adjudication.Record{Type: adjudication.TypeIssue, Repo: adjTestRepo}, world.row)
	if facts.AuthorTrusted {
		t.Fatal("an author the merge lanes do not trust read as trusted")
	}
	kind := adjudicationKind(adjudication.Record{Type: adjudication.TypeIssue, Repo: adjTestRepo}, world.row, forge.ChangeFacts{}, facts.AuthorTrusted)
	if kind.Author != "untrusted" {
		t.Fatalf("issue kind author = %q, want untrusted", kind.Author)
	}
	world.row.Author = "sam"
	if facts, _ = s.recommendationFacts(context.Background(), adjudication.Record{Type: adjudication.TypeIssue, Repo: adjTestRepo}, world.row); !facts.AuthorTrusted {
		t.Fatal("a merge-lane-trusted author read as untrusted")
	}
	if kind := adjudicationKind(adjudication.Record{Type: adjudication.TypeIssue, Repo: adjTestRepo}, world.row, forge.ChangeFacts{}, facts.AuthorTrusted); kind.Author != "trusted" {
		t.Fatalf("issue kind author = %q, want trusted", kind.Author)
	}
	// A change whose facts could not be read is untrusted too: its author's
	// trust was not read either.
	world.row = recAsking("pr")
	if kind := adjudicationKind(adjudication.Record{Type: adjudication.TypeChange, Repo: adjTestRepo}, world.row, forge.ChangeFacts{}, false); kind.Author != "untrusted" {
		t.Fatalf("unread change kind author = %q, want untrusted", kind.Author)
	}
}

func TestRecommendationTunedCautious(t *testing.T) {
	s, world := tuningServer(t, "on")
	kind := tuningSeed(t, s, world, 20, false)
	if got := s.adjudicatorTrack().Stance(kind); got != adjudication.StanceCautious {
		t.Fatalf("seed stance = %q, want cautious", got)
	}
	rec := recStored(t, s, nil)
	if rec.Recommendation != adjudication.NeedsOwner || rec.Requested != adjudication.Approve || !rec.Tuned ||
		rec.Stance != adjudication.StanceCautious || rec.Author != "sam" {
		t.Fatalf("stored %+v, want the guess replaced with needs-owner, the author read", rec)
	}
	if rec.Reason != "Green on this head and the review approved it." || len(rec.Checked) != 0 {
		t.Fatalf("tuning wrote over the adjudicator's words: %+v", rec)
	}
	shown := recShown(s, recRow(recHead, true))
	if shown == nil || shown.Recommendation != adjudication.NeedsOwner ||
		shown.Says != "The adjudicator would recommend approve, but people often decide otherwise on items like this: the owner decides." {
		t.Fatalf("row recommendation = %+v", shown)
	}
}

// Observe, the default, and off, freeze every threshold: the stance the
// record supports changes nothing the hive stores.
func TestRecommendationTuningFrozenOffAndObserve(t *testing.T) {
	for _, mode := range []string{"", "observe", "off", "nonsense"} {
		s, world := tuningServer(t, mode)
		kind := tuningSeed(t, s, world, 20, false)
		if got := s.adjudicatorTrack().Stance(kind); got != adjudication.StanceCautious {
			t.Fatalf("seed stance = %q, want cautious", got)
		}
		rec := recStored(t, s, nil)
		if rec.Recommendation != adjudication.Approve || rec.Tuned || rec.Stance != adjudication.StanceNeutral {
			t.Fatalf("mode %q stored %+v, want the guess as given", mode, rec)
		}
	}
}

// A confident kind hedges less, in wording only: the recommendation stands,
// and an approval the facts refuse is still refused.
func TestRecommendationTunedConfident(t *testing.T) {
	s, world := tuningServer(t, "on")
	kind := tuningSeed(t, s, world, 35, true)
	if got := s.adjudicatorTrack().Stance(kind); got != adjudication.StanceConfident {
		t.Fatalf("seed stance = %q, want confident", got)
	}
	rec := recStored(t, s, nil)
	if rec.Recommendation != adjudication.Approve || rec.Tuned || rec.Stance != adjudication.StanceConfident {
		t.Fatalf("stored %+v, want the approval as given with the confident stance", rec)
	}
	if shown := recShown(s, recRow(recHead, true)); shown == nil ||
		shown.Says != "The adjudicator would recommend: approve. On items like this, people have agreed." {
		t.Fatalf("row recommendation = %+v", shown)
	}
	// The fact check stands behind every stance: a failing check refuses the
	// approval a confident kind would have kept.
	world.change.Checks = append(world.change.Checks, adjudication.CheckResult{Name: "coverage", State: adjudication.CheckFailed})
	refused := recStored(t, s, nil)
	recWantRefused(t, refused, adjudication.FactCheckFailed)
	if refused.Stance != adjudication.StanceConfident || refused.Tuned {
		t.Fatalf("a refused record carries the stance twice: %+v", refused)
	}
}

// The track record's answer carries the self-tuning state: the mode and every
// tuned kind.
func TestRecommendationTuningStateInTrackRecord(t *testing.T) {
	s, world := tuningServer(t, "on")
	kind := tuningSeed(t, s, world, 20, false)
	rr := httptest.NewRecorder()
	s.handleAdjudicatorTrackRecord(rr, httptest.NewRequest(http.MethodGet, "/api/adjudicator/track-record?days=1", nil))
	var out adjudicatorTrackRecord
	ytDecode(t, rr, &out)
	if rr.Code != http.StatusOK || out.Tuning.Mode != adjudication.TuningOn || len(out.Tuning.Kinds) != 1 {
		t.Fatalf("track record = %d %+v", rr.Code, out.Tuning)
	}
	got := out.Tuning.Kinds[0]
	if got.Kind != kind || got.Stance != adjudication.StanceCautious || got.Step == nil ||
		got.Step.Evidence.Cases != 20 || got.Step.From != adjudication.StanceNeutral || got.Step.To != adjudication.StanceCautious {
		t.Fatalf("tuned kind = %+v, want the seeded kind, cautious, with its evidence", got)
	}
	// A hive that never switched it on still answers, with the default mode.
	frozen, frozenWorld := tuningServer(t, "")
	tuningSeed(t, frozen, frozenWorld, 20, false)
	rr = httptest.NewRecorder()
	frozen.handleAdjudicatorTrackRecord(rr, httptest.NewRequest(http.MethodGet, "/api/adjudicator/track-record?days=1", nil))
	out = adjudicatorTrackRecord{}
	ytDecode(t, rr, &out)
	if out.Tuning.Mode != adjudication.TuningObserve {
		t.Fatalf("mode = %q, want observe", out.Tuning.Mode)
	}
}
