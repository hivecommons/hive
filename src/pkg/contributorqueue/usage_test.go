package contributorqueue

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/contributorusage"
)

// dueIssue is an actionable issue due at due.
func dueIssue(n int, due time.Time, extra ...string) Issue {
	is := actionable(n, extra...)
	is.DueAt = due
	return is
}

func TestFrozenReportMakesClaimTakeoverEligible(t *testing.T) {
	ref := Ref{repo, 1}
	st := newStore(dueIssue(1, t0.Add(2*time.Hour)))
	s, ck := newService(st, Options{})
	ctx := context.Background()
	mustClaim(t, s, muse, ref)

	// Due in 2h, quota back in 24h: the task cannot wait for the holder.
	if _, err := s.ReportUsage(muse, "frozen", t0.Add(24*time.Hour)); err != nil {
		t.Fatalf("report_usage: %v", err)
	}
	ck.advance(time.Minute) // well inside the 30m TTL
	reaped, err := s.Reap(ctx)
	if err != nil || !reflect.DeepEqual(reaped, []Ref{ref}) {
		t.Fatalf("reap = %v err=%v, want the frozen holder's claim reopened", reaped, err)
	}
	if want := []string{ApprovedDirectionLabel, HiveLiteActionableLabel, StageActionable}; !reflect.DeepEqual(st.labels(ref), want) {
		t.Errorf("labels = %v, want %v", st.labels(ref), want)
	}
	if l := st.ledger(ref); !strings.Contains(l, "(expired)") || !strings.Contains(l, "takeover-eligible: due ") {
		t.Errorf("ledger = %q, want an expired record naming the takeover", l)
	}
	if len(s.WhoAmI(muse).Claims) != 0 {
		t.Error("frozen holder still lists the claim")
	}
	// Another agent may take it over at once.
	mustClaim(t, s, codex, ref)
}

func TestOKReportRestoresClaim(t *testing.T) {
	ref := Ref{repo, 1}
	st := newStore(dueIssue(1, t0.Add(2*time.Hour)))
	s, ck := newService(st, Options{})
	ctx := context.Background()
	mustClaim(t, s, muse, ref)

	if _, err := s.ReportUsage(muse, "frozen", t0.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	is, _ := st.Issue(ctx, ref)
	if _, _, ok := s.usageTakeover(is, ck.now()); !ok {
		t.Fatal("frozen report did not make the claim takeover-eligible")
	}
	ck.advance(time.Minute)
	sum, err := s.ReportUsage(muse, "ok", time.Time{})
	if err != nil || sum.State != contributorusage.StateOK {
		t.Fatalf("ok report = %+v err=%v", sum, err)
	}
	if reaped, err := s.Reap(ctx); err != nil || len(reaped) != 0 {
		t.Fatalf("reap after ok report = %v err=%v, want nothing", reaped, err)
	}
	if !hasLabel(st.labels(ref), StageClaimed) || len(s.WhoAmI(muse).Claims) != 1 {
		t.Errorf("ok report did not restore the claim: labels=%v", st.labels(ref))
	}
}

func TestUnknownDoesNotReapEarly(t *testing.T) {
	a, b := Ref{repo, 1}, Ref{repo, 2}
	// Both are due before any reset could come: only a frozen reading may
	// still release them early.
	st := newStore(dueIssue(1, t0.Add(time.Minute), "priority/high"), dueIssue(2, t0.Add(time.Minute), "priority/high"))
	s, ck := newService(st, Options{})
	ctx := context.Background()
	mustClaim(t, s, muse, a)
	mustClaim(t, s, codex, b) // codex never reports at all

	if _, err := s.ReportUsage(muse, "unknown", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	ck.advance(29 * time.Minute)
	if reaped, err := s.Reap(ctx); err != nil || len(reaped) != 0 {
		t.Fatalf("reap with unknown usage = %v err=%v, want nothing before the TTL", reaped, err)
	}
	if reaped, err := s.ReapRepo(ctx, repo); err != nil || len(reaped) != 0 {
		t.Fatalf("reap-repo with unknown usage = %v err=%v", reaped, err)
	}
	// A frozen reading that has lapsed (its resets_at passed) reads as
	// unknown too.
	if _, err := s.ReportUsage(codex, "frozen", ck.now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if reaped, _ := s.Reap(ctx); len(reaped) != 0 {
		t.Fatalf("lapsed freeze reaped %v", reaped)
	}
	// The TTL still applies.
	ck.advance(2 * time.Minute)
	if reaped, err := s.Reap(ctx); err != nil || !reflect.DeepEqual(reaped, []Ref{a, b}) {
		t.Fatalf("reap after the TTL = %v err=%v", reaped, err)
	}
	if strings.Contains(st.ledger(a), "takeover-eligible") {
		t.Errorf("TTL expiry recorded as a usage takeover: %q", st.ledger(a))
	}
}

func TestHighPriorityTakeoverAfterMultipleDaysFrozen(t *testing.T) {
	ref := Ref{repo, 1}
	st := newStore(actionable(1, "priority/critical-urgent"))
	s, ck := newService(st, Options{TTL: 72 * time.Hour})
	ctx := context.Background()
	mustClaim(t, s, muse, ref)
	if _, err := s.ReportUsage(muse, "frozen", t0.Add(10*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	ck.advance(time.Hour)
	if _, err := s.Heartbeat(ctx, muse, ref, "", ""); err != nil {
		t.Fatal(err)
	}
	ck.advance(46 * time.Hour) // frozen 47h: not yet multiple days
	if reaped, err := s.Reap(ctx); err != nil || len(reaped) != 0 {
		t.Fatalf("reap at 47h frozen = %v err=%v", reaped, err)
	}
	ck.advance(2 * time.Hour)
	if reaped, err := s.Reap(ctx); err != nil || !reflect.DeepEqual(reaped, []Ref{ref}) {
		t.Fatalf("reap at 49h frozen = %v err=%v", reaped, err)
	}
	if !strings.Contains(st.ledger(ref), "high priority and holder frozen since") {
		t.Errorf("ledger = %q", st.ledger(ref))
	}
}

func TestReapRepoTakesOverFrozenClaimAfterRestart(t *testing.T) {
	ref := Ref{repo, 1}
	st := newStore(dueIssue(1, t0.Add(time.Hour)))
	s1, ck := newService(st, Options{})
	ctx := context.Background()
	mustClaim(t, s1, muse, ref)

	// A second writer that never saw the claim, sharing the usage ledger.
	s2 := New(st, Options{LedgerAuthor: relayLogin, Now: ck.now, Usage: s1.opts.Usage})
	if reaped, _ := s2.ReapRepo(ctx, repo); len(reaped) != 0 {
		t.Fatalf("reap-repo with no usage report = %v", reaped)
	}
	if _, err := s2.ReportUsage(muse, "frozen", t0.Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	reaped, err := s2.ReapRepo(ctx, repo)
	if err != nil || !reflect.DeepEqual(reaped, []Ref{ref}) {
		t.Fatalf("reap-repo = %v err=%v", reaped, err)
	}
	// The writer that made the claim did not, so the pool label stays off.
	if want := []string{ApprovedDirectionLabel, StageActionable}; !reflect.DeepEqual(st.labels(ref), want) {
		t.Errorf("labels = %v, want %v", st.labels(ref), want)
	}
}

func TestAnotherAgentsUsageNeverReleasesClaim(t *testing.T) {
	ref := Ref{repo, 1}
	st := newStore(dueIssue(1, t0.Add(time.Hour)))
	s, ck := newService(st, Options{})
	mustClaim(t, s, muse, ref)
	if _, err := s.ReportUsage(codex, "frozen", t0.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	ck.advance(time.Minute)
	if reaped, err := s.Reap(context.Background()); err != nil || len(reaped) != 0 {
		t.Fatalf("reap = %v err=%v", reaped, err)
	}
}

func TestResetsAtShownInWhoamiAndList(t *testing.T) {
	st := newStore(actionable(1), actionable(2))
	s, _ := newService(st, Options{})
	ctx := context.Background()
	resets := t0.Add(5 * time.Hour)

	if id := s.WhoAmI(muse); id.Usage.State != contributorusage.StateUnknown || id.Usage.ResetsAt != nil {
		t.Errorf("whoami before any report: %+v", id.Usage)
	}
	if _, err := s.ReportUsage(muse, "Frozen", resets); err != nil {
		t.Fatal(err)
	}
	id := s.WhoAmI(muse)
	if id.Usage.State != contributorusage.StateFrozen || id.Usage.ResetsAt == nil || !id.Usage.ResetsAt.Equal(resets) {
		t.Fatalf("whoami usage = %+v, want frozen until %s", id.Usage, resets)
	}
	if id.Usage.Source != contributorusage.SourceSelf {
		t.Errorf("whoami usage source = %q", id.Usage.Source)
	}
	raw, _ := json.Marshal(id)
	if !strings.Contains(string(raw), `"resets_at":"`+resets.Format(time.RFC3339)+`"`) {
		t.Errorf("whoami JSON lacks resets_at: %s", raw)
	}

	list, err := s.ListTasksWithUsage(ctx, muse, repo, 0)
	if err != nil || len(list.Tasks) != 2 {
		t.Fatalf("list = %+v err=%v", list, err)
	}
	if list.Usage.ResetsAt == nil || !list.Usage.ResetsAt.Equal(resets) {
		t.Errorf("list usage = %+v", list.Usage)
	}
	raw, _ = json.Marshal(list)
	if !strings.Contains(string(raw), `"resets_at":"`+resets.Format(time.RFC3339)+`"`) {
		t.Errorf("list JSON lacks resets_at: %s", raw)
	}
	if got := s.UsageStatus(codex); got.State != contributorusage.StateUnknown {
		t.Errorf("codex usage = %+v, want unknown", got)
	}
}

func TestReportUsageRefusesBadInput(t *testing.T) {
	s, _ := newService(newStore(), Options{})
	if _, err := s.ReportUsage(Agent{ID: "no-sponsor"}, "ok", time.Time{}); err != ErrBadAgentID {
		t.Errorf("bad agent id err = %v", err)
	}
	if _, err := s.ReportUsage(muse, "asleep", time.Time{}); err == nil {
		t.Error("unknown state accepted")
	}
	var reported bool
	for _, e := range s.Events() {
		reported = reported || e.Action == "report-usage"
	}
	if reported {
		t.Error("a refused report was audited")
	}
	if _, err := s.ReportUsage(muse, "limited", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if ev := s.Events(); len(ev) != 1 || ev[0].Action != "report-usage" || ev[0].Agent != muse.ID {
		t.Errorf("events = %+v", ev)
	}
}
