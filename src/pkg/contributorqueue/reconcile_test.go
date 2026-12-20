package contributorqueue

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/issueclaim"
)

// hiveView is what the hive's issue reconciler reads: issueclaim.Latest
// over the issue's comments (pkg/github issue_claims.go forgeClaimFor),
// clamped to the hive's claim TTL.
func hiveView(t *testing.T, st *fakeStore, ref Ref, now time.Time) (issueclaim.Claim, bool) {
	t.Helper()
	is, err := st.Issue(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	bodies := make([]string, 0, len(is.Comments))
	for _, c := range is.Comments {
		bodies = append(bodies, c.Body)
	}
	c, found := issueclaim.Latest(bodies, issueclaim.DefaultTTL)
	return c, found && c.Live(now)
}

// A contributor-MCP claim must read as a live claim to the hive's own
// reconciler, or the reconciler derives the issue back to stage/010 and
// the claim's submit can never land.
func TestClaimIsVisibleToTheHiveReconciler(t *testing.T) {
	ctx := context.Background()
	st := newStore(actionable(1))
	s, ck := newService(st, Options{})
	ref := Ref{repo, 1}
	mustClaim(t, s, muse, ref)
	c, live := hiveView(t, st, ref, ck.now())
	if !live || c.Identity != muse.ID || c.Kind != "contributor" {
		t.Fatalf("hive view after claim = %+v live=%v", c, live)
	}
	// Heartbeats past the hive's TTL from the first claim keep the claim
	// live there: each write restamps at=, so the TTL clamp never bites.
	for i := 0; i < 12; i++ {
		ck.advance(25 * time.Minute)
		if _, err := s.Heartbeat(ctx, muse, ref, "working", ""); err != nil {
			t.Fatal(err)
		}
	}
	if c, live := hiveView(t, st, ref, ck.now()); !live || c.Identity != muse.ID {
		t.Fatalf("hive view after 5h of heartbeats = %+v live=%v", c, live)
	}
	if err := s.Release(ctx, muse, ref, "done"); err != nil {
		t.Fatal(err)
	}
	if c, live := hiveView(t, st, ref, ck.now()); live {
		t.Fatalf("hive view after release = %+v, want lapsed", c)
	}
}

// A race loser's withdrawn comment carries no hive:claim record, so the
// winner's stays the latest one the reconciler reads.
func TestWithdrawnLoserDoesNotShadowWinnerForTheHive(t *testing.T) {
	st := newStore(actionable(1))
	s, _ := newService(st, Options{})
	ref := Ref{repo, 1}
	st.beforeReread = func(ref Ref) {
		st.mu.Lock()
		defer st.mu.Unlock()
		is := st.issues[ref]
		rival := Comment{ID: 50, Author: relayLogin, Body: ledgerBody("rival/agent", t0.Add(-time.Second), t0.Add(20*time.Minute), statusClaimed, "")}
		is.Comments = append([]Comment{rival}, is.Comments...)
	}
	if _, err := s.Claim(context.Background(), muse, ref, 0); !errors.As(err, new(*ErrClaimed)) {
		t.Fatalf("err = %v", err)
	}
	if c, live := hiveView(t, st, ref, t0); !live || c.Identity != "rival/agent" {
		t.Fatalf("hive view after a withdrawn loser = %+v live=%v", c, live)
	}
}

// A claim whose label writes fail after its ledger comment landed is
// rolled back: no issue is left at stage/020 under a live record, and the
// next agent can take it.
func TestClaimRollsBackWhenLabelWritesFail(t *testing.T) {
	ctx := context.Background()
	ref := Ref{repo, 1}
	before := actionable(1).Labels

	t.Run("comment write fails: nothing written", func(t *testing.T) {
		st := newStore(actionable(1))
		s, _ := newService(st, Options{})
		st.fail["create"] = errors.New("boom")
		if _, err := s.Claim(ctx, muse, ref, 0); err == nil {
			t.Fatal("claim succeeded")
		}
		if got := st.labels(ref); !sameLabels(got, before) || st.commentCount() != 0 {
			t.Fatalf("labels = %v comments = %d", got, st.commentCount())
		}
	})

	t.Run("label add fails: comment withdrawn, labels untouched", func(t *testing.T) {
		st := newStore(actionable(1))
		s, _ := newService(st, Options{})
		st.fail["add"] = errors.New("boom")
		if _, err := s.Claim(ctx, muse, ref, 0); err == nil {
			t.Fatal("claim succeeded")
		}
		delete(st.fail, "add")
		if got := st.labels(ref); !sameLabels(got, before) {
			t.Fatalf("labels after rollback = %v", got)
		}
		if _, live := hiveView(t, st, ref, t0); live {
			t.Fatal("rolled-back claim still live for the hive")
		}
		if len(s.WhoAmI(muse).Claims) != 0 {
			t.Fatal("rolled-back claim remembered")
		}
		mustClaim(t, s, codex, ref)
	})

	t.Run("label remove fails: labels restored", func(t *testing.T) {
		st := newStore(actionable(1))
		s, _ := newService(st, Options{})
		st.failAfter("remove", 1)
		if _, err := s.Claim(ctx, muse, ref, 0); err == nil {
			t.Fatal("claim succeeded")
		}
		delete(st.fail, "remove")
		if got := st.labels(ref); !sameLabels(got, before) {
			t.Fatalf("labels after rollback = %v, want %v", got, before)
		}
		mustClaim(t, s, codex, ref)
	})

	t.Run("rollback itself fails: the issue stays reclaimable", func(t *testing.T) {
		st := newStore(actionable(1))
		s, _ := newService(st, Options{})
		st.fail["remove"] = errors.New("boom")
		if _, err := s.Claim(ctx, muse, ref, 0); err == nil {
			t.Fatal("claim succeeded")
		}
		delete(st.fail, "remove")
		if Stage(st.labels(ref)) != StageClaimed {
			t.Fatalf("labels = %v, want the half-written 020", st.labels(ref))
		}
		if tasks, err := s.ListTasks(ctx, codex, repo, 0); err != nil || len(tasks) != 1 {
			t.Fatalf("tasks after a failed rollback = %+v err=%v", tasks, err)
		}
		mustClaim(t, s, codex, ref)
	})
}

// A person's hive:claim posted after the agent's ledger comment supersedes
// the agent's claim, even in the writer that remembers it.
func TestNewerHiveClaimSupersedesAgentClaim(t *testing.T) {
	ctx := context.Background()
	st := newStore(actionable(1))
	s, ck := newService(st, Options{})
	ref := Ref{repo, 1}
	mustClaim(t, s, muse, ref)
	ck.advance(time.Minute)
	st.mu.Lock()
	st.issues[ref].Comments = append(st.issues[ref].Comments, Comment{ID: 900, Author: relayLogin, Body: issueclaim.CommentBody("kellyaa", ck.now(), ck.now().Add(time.Hour))})
	st.mu.Unlock()
	is, _ := st.Issue(ctx, ref)
	if who, id, ok := holder(is, DefaultTTL, relayLogin, ck.now()); !ok || who != "kellyaa" || id != 0 {
		t.Fatalf("holder = %q %d %v, want kellyaa", who, id, ok)
	}
	if _, err := s.Heartbeat(ctx, muse, ref, "", ""); !errors.As(err, new(*ErrNoClaim)) {
		t.Fatalf("heartbeat after a person's newer claim err = %v", err)
	}
	// An older hive claim does not outrank the agent's ledger.
	st2 := newStore(actionable(2))
	st2.issues[Ref{repo, 2}].Comments = []Comment{{ID: 1, Author: relayLogin, Body: issueclaim.CommentBody("kellyaa", t0.Add(-time.Hour), t0.Add(-time.Minute))}}
	s2, _ := newService(st2, Options{})
	mustClaim(t, s2, muse, Ref{repo, 2})
	if _, err := s2.Heartbeat(ctx, muse, Ref{repo, 2}, "", ""); err != nil {
		t.Fatalf("heartbeat over an older lapsed hive claim: %v", err)
	}
}

func TestTierAllowsRefusesUnknownRequirement(t *testing.T) {
	if tierAllows(TierMaintainerSponsored, "admin") {
		t.Error("unknown required tier allowed")
	}
	if !tierAllows("", TierNewcomer) || tierAllows("", TierContributor) || tierAllows("bogus", TierContributor) {
		t.Error("empty or unknown agent tier not read as newcomer")
	}
}

func sameLabels(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, l := range b {
		if !hasLabel(a, l) {
			return false
		}
	}
	return true
}

// A stale claim reclaimed by another agent must read as the new claim to the
// hive. Both records would otherwise be written in the same second, and
// issueclaim.Latest keeps the first on an equal start time, so the expired
// (earlier) comment would win and the reclaim's submit could never land.
func TestStaleReclaimIsVisibleToTheHiveReconciler(t *testing.T) {
	ctx := context.Background()
	st := newStore(actionable(1))
	s, ck := newService(st, Options{})
	ref := Ref{repo, 1}
	mustClaim(t, s, muse, ref)
	ck.advance(DefaultTTL + time.Minute)
	if _, err := s.Claim(ctx, codex, ref, 0); err != nil {
		t.Fatalf("reclaim: %v", err)
	}
	c, live := hiveView(t, st, ref, ck.now())
	if !live || c.Identity != codex.ID {
		t.Fatalf("hive view after a stale reclaim = %+v live=%v, want %s", c, live, codex.ID)
	}
}
