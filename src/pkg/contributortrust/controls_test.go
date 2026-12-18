package contributortrust

import (
	"strings"
	"testing"
	"time"
)

func TestLimiterRequestBudget(t *testing.T) {
	l := NewLimiter(RateLimits{RequestsPerMinute: 3, WritesPerMinute: 2, AbuseDenials: 100})
	now := t0
	for i := 0; i < 3; i++ {
		if v := l.Allow("a", false, now); !v.Allowed {
			t.Fatalf("request %d refused: %+v", i, v)
		}
	}
	v := l.Allow("a", false, now.Add(time.Second))
	if v.Allowed || v.Reason != "rate-limited" || v.RetryAfter <= 0 {
		t.Fatalf("4th request = %+v, want rate-limited with retry", v)
	}
	if v := l.Allow("b", false, now); !v.Allowed {
		t.Fatal("another key must have its own budget")
	}
	if v := l.Allow("a", false, now.Add(time.Minute+time.Second)); !v.Allowed {
		t.Fatalf("budget did not refill after the window: %+v", v)
	}
}

func TestLimiterWriteBudgetIsSmaller(t *testing.T) {
	l := NewLimiter(RateLimits{RequestsPerMinute: 10, WritesPerMinute: 1, AbuseDenials: 100})
	if v := l.Allow("a", true, t0); !v.Allowed {
		t.Fatalf("first write refused: %+v", v)
	}
	if v := l.Allow("a", true, t0); v.Allowed || v.Reason != "write-rate-limited" {
		t.Fatalf("second write = %+v, want write-rate-limited", v)
	}
	if v := l.Allow("a", false, t0); !v.Allowed {
		t.Fatal("reads must still pass when only the write budget is spent")
	}
}

func TestLimiterAbuseCooldown(t *testing.T) {
	l := NewLimiter(RateLimits{RequestsPerMinute: 1, AbuseDenials: 3, AbuseWindow: time.Minute, AbuseCooldown: 10 * time.Minute})
	l.Allow("a", false, t0)
	for i := 0; i < 2; i++ {
		if v := l.Allow("a", false, t0); v.Allowed || v.Reason != "rate-limited" {
			t.Fatalf("denial %d = %+v", i, v)
		}
	}
	v := l.Allow("a", false, t0)
	if v.Allowed || v.Reason != "abuse-cooldown" || v.RetryAfter != 10*time.Minute {
		t.Fatalf("third denial = %+v, want abuse-cooldown for 10m", v)
	}
	if _, ok := l.CooledUntil("a", t0); !ok {
		t.Fatal("CooledUntil must report the cooldown")
	}
	// Even after the minute budget refills the key stays refused.
	if v := l.Allow("a", false, t0.Add(2*time.Minute)); v.Allowed || v.Reason != "abuse-cooldown" {
		t.Fatalf("during cooldown = %+v", v)
	}
	if v := l.Allow("a", false, t0.Add(11*time.Minute)); !v.Allowed {
		t.Fatalf("after cooldown = %+v, want allowed", v)
	}
}

func TestLimiterPenalizeAndForget(t *testing.T) {
	l := NewLimiter(RateLimits{AbuseDenials: 2, AbuseCooldown: time.Hour})
	if v := l.Penalize("a", t0); !v.Allowed {
		t.Fatalf("first penalty = %+v, want no cooldown yet", v)
	}
	if v := l.Penalize("a", t0); v.Allowed || v.Reason != "abuse-cooldown" {
		t.Fatalf("second penalty = %+v, want cooldown", v)
	}
	l.Forget("a")
	if v := l.Allow("a", true, t0); !v.Allowed {
		t.Fatalf("after Forget = %+v", v)
	}
}

func TestRateLimitDefaultsAndClamp(t *testing.T) {
	l := NewLimiter(RateLimits{RequestsPerMinute: MaxRateLimit * 10})
	got := l.Limits()
	if got.RequestsPerMinute != MaxRateLimit {
		t.Fatalf("RequestsPerMinute = %d, want clamped to %d", got.RequestsPerMinute, MaxRateLimit)
	}
	if got.WritesPerMinute != DefaultWritesPerMinute || got.AbuseDenials != DefaultAbuseDenials || got.AbuseWindow != DefaultAbuseWindow || got.AbuseCooldown != DefaultAbuseCooldown {
		t.Fatalf("defaults not applied: %+v", got)
	}
}

func TestKillSwitchScopes(t *testing.T) {
	k := NewKillSwitch()
	if _, ok := k.Stopped("hanthor/muse", "hivecommons/hive"); ok {
		t.Fatal("empty switch must stop nobody")
	}
	k.Stop("", "hivecommons/hive", "incident", "andy", t0)
	if s, ok := k.Stopped("hanthor/muse", "hivecommons/hive"); !ok || s.Scope() != "hivecommons/hive" {
		t.Fatalf("repo switch = %+v ok=%v", s, ok)
	}
	if _, ok := k.Stopped("hanthor/muse", "hivecommons/other"); ok {
		t.Fatal("repo switch must not leak to another repo")
	}
	k.Stop("Hanthor/Muse", "", "misbehaving", "andy", t0.Add(time.Minute))
	if s, ok := k.Stopped("hanthor/muse", "hivecommons/other"); !ok || s.Reason != "misbehaving" {
		t.Fatalf("agent switch (case-insensitive) = %+v ok=%v", s, ok)
	}
	if !k.Resume("", "hivecommons/hive") {
		t.Fatal("Resume must report the repo switch it lifted")
	}
	if _, ok := k.Stopped("hanthor/muse", "hivecommons/hive"); !ok {
		t.Fatal("lifting the repo switch must not lift the agent switch")
	}
	if k.Resume("", "hivecommons/hive") {
		t.Fatal("Resume of a lifted switch must report false")
	}
	k.Stop("", "", "endpoint down", "andy", t0.Add(2*time.Minute))
	if s, ok := k.Stopped("someone/else", "x/y"); !ok || s.Scope() != "all" {
		t.Fatalf("global switch = %+v ok=%v", s, ok)
	}
	list := k.List()
	if len(list) != 2 || list[0].Scope() != "all" || list[1].Scope() != "Hanthor/Muse" {
		t.Fatalf("List = %+v, want newest first", list)
	}
}

func TestAuditQueryAndCapacity(t *testing.T) {
	a := NewAudit(3)
	var sunk []uint64
	a.Sink = func(e AuditEntry) { sunk = append(sunk, e.Seq) }
	for i := 1; i <= 5; i++ {
		agent := "a/one"
		if i%2 == 0 {
			agent = "b/two"
		}
		a.Record(AuditEntry{At: t0.Add(time.Duration(i) * time.Minute), Agent: agent, Repo: "o/r", Issue: i, Action: ActionClaim, Outcome: OutcomeAllowed})
	}
	if a.Len() != 3 {
		t.Fatalf("Len = %d, want ring capacity 3", a.Len())
	}
	if len(sunk) != 5 || sunk[4] != 5 {
		t.Fatalf("Sink saw %v, want every entry in order", sunk)
	}
	got := a.Query(AuditQuery{Agent: "a/one"})
	if len(got) != 2 || got[0].Issue != 5 || got[1].Issue != 3 {
		t.Fatalf("Query(agent) = %+v, want issues 5,3 newest first", got)
	}
	if got := a.Query(AuditQuery{Since: t0.Add(5 * time.Minute)}); len(got) != 1 || got[0].Issue != 5 {
		t.Fatalf("Query(since) = %+v", got)
	}
	if got := a.Query(AuditQuery{Limit: 1}); len(got) != 1 || got[0].Seq != 5 {
		t.Fatalf("Query(limit) = %+v", got)
	}
	if got := a.Query(AuditQuery{Outcome: OutcomeDenied}); len(got) != 0 {
		t.Fatalf("Query(denied) = %+v, want none", got)
	}
}

func TestScrubNote(t *testing.T) {
	in := "see https://user:hunter2@example.com/x and token ghp_" + strings.Repeat("a", 36) + " \x1b[31mred\x1b[0m\tok"
	out, n := ScrubNote(in)
	if strings.Contains(out, "hunter2") || strings.Contains(out, "ghp_"+strings.Repeat("a", 10)) {
		t.Fatalf("secrets survived: %q", out)
	}
	if n < 2 {
		t.Fatalf("redactions = %d, want at least the URL credential and the token", n)
	}
	if strings.Contains(out, "\x1b") {
		t.Fatalf("control characters survived: %q", out)
	}
	if !strings.Contains(out, "<redacted:url-credentials>@example.com") {
		t.Fatalf("URL credential marker missing: %q", out)
	}
	long, _ := ScrubNote(strings.Repeat("x", MaxNoteLength+50))
	if len(long) != MaxNoteLength {
		t.Fatalf("len = %d, want truncated to %d", len(long), MaxNoteLength)
	}
	if out, n := ScrubNote("plain note"); out != "plain note" || n != 0 {
		t.Fatalf("plain note changed: %q %d", out, n)
	}
}
