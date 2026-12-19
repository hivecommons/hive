package contributortrust

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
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
	// Bidi overrides, zero-width and BOM characters are invisible in
	// published text and can make it read differently from what it says.
	if out, _ := ScrubNote("safe\u202Eexe.txt\u200B\u2066x\u2069\uFEFF\u2028y\u2029z"); out != "safeexe.txtxyz" {
		t.Fatalf("format characters survived: %q", out)
	}
	if out, n := ScrubNote("plain note"); out != "plain note" || n != 0 {
		t.Fatalf("plain note changed: %q %d", out, n)
	}
}

func TestLimiterSweepEvictsIdleKeys(t *testing.T) {
	l := NewLimiter(RateLimits{RequestsPerMinute: 1, AbuseDenials: 2, AbuseWindow: time.Minute, AbuseCooldown: 5 * time.Minute})
	for i := 0; i < 50; i++ {
		l.Allow(fmt.Sprintf("203.0.113.%d", i), false, t0)
	}
	l.Allow("hot", false, t0) // second request below trips the denial, third the cooldown
	l.Allow("hot", false, t0)
	l.Allow("hot", false, t0)
	if l.Keys() != 51 {
		t.Fatalf("Keys = %d, want 51 before the sweep", l.Keys())
	}
	if n := l.Sweep(t0.Add(2 * time.Minute)); n != 50 {
		t.Fatalf("Sweep dropped %d, want the 50 idle addresses", n)
	}
	if l.Keys() != 1 {
		t.Fatalf("Keys = %d, want only the cooled key kept", l.Keys())
	}
	if n := l.Sweep(t0.Add(10 * time.Minute)); n != 1 || l.Keys() != 0 {
		t.Fatalf("after the cooldown: dropped %d, Keys = %d", n, l.Keys())
	}
	// Allow sweeps on its own once SweepInterval has passed.
	l.Allow("a", false, t0.Add(20*time.Minute))
	l.Allow("b", false, t0.Add(21*time.Minute+time.Second))
	if l.Keys() != 1 {
		t.Fatalf("Keys = %d, want Allow to have evicted the idle key", l.Keys())
	}
}

func TestKillSwitchPersistsThroughOnChangeAndRestore(t *testing.T) {
	k := NewKillSwitch()
	var saved []Switch
	k.OnChange = func(s []Switch) { saved = s }
	k.Stop("hanthor/muse", "", "misbehaving", "andy", t0)
	k.Stop("", "o/r", "incident", "andy", t0.Add(time.Minute))
	if len(saved) != 2 {
		t.Fatalf("OnChange saw %d switches, want 2", len(saved))
	}
	k.Resume("", "o/r")
	if len(saved) != 1 || saved[0].Agent != "hanthor/muse" {
		t.Fatalf("OnChange after Resume = %+v", saved)
	}
	calls := 0
	k.OnChange = func([]Switch) { calls++ }
	if k.Resume("", "o/r") || calls != 0 {
		t.Fatal("Resume of a lifted switch must not report a change")
	}

	fresh := NewKillSwitch()
	if !fresh.Restore(saved) {
		t.Fatal("Restore of a persisted set must report success")
	}
	if s, ok := fresh.Stopped("Hanthor/Muse", "any/repo"); !ok || s.Reason != "misbehaving" {
		t.Fatalf("restored switch = %+v ok=%v", s, ok)
	}
	// A failed load hands Restore nil; that must not lift the switches.
	if fresh.Restore(nil) {
		t.Fatal("Restore(nil) must be refused")
	}
	if _, ok := fresh.Stopped("hanthor/muse", "any/repo"); !ok {
		t.Fatal("Restore(nil) lifted a switch")
	}
	// An empty, non-nil set is a genuine empty set.
	if !fresh.Restore([]Switch{}) {
		t.Fatal("Restore of an empty set must succeed")
	}
	if _, ok := fresh.Stopped("hanthor/muse", "any/repo"); ok {
		t.Fatal("Restore of an empty set left a switch")
	}
	// Clear is the explicit way to lift everything, and it persists.
	fresh.Restore(saved)
	var cleared []Switch
	fresh.OnChange = func(s []Switch) { cleared = s }
	fresh.Clear()
	if cleared == nil || len(cleared) != 0 || fresh.Snapshot() == nil || len(fresh.Snapshot()) != 0 {
		t.Fatalf("Clear persisted %+v, want an empty set", cleared)
	}
}

func TestKillSwitchOnChangeSnapshotsArriveInChangeOrder(t *testing.T) {
	k := NewKillSwitch()
	var mu sync.Mutex
	var last []Switch
	k.OnChange = func(s []Switch) {
		mu.Lock()
		defer mu.Unlock()
		last = s
	}
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(2)
		agent := "agent/" + strconv.Itoa(i)
		go func() {
			defer wg.Done()
			k.Stop(agent, "", "flood", "andy", t0)
		}()
		go func() {
			defer wg.Done()
			k.Stop("", "repo/"+agent, "flood", "andy", t0)
		}()
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	// The last snapshot delivered must be the full set: no concurrent change
	// may have been persisted out of order and dropped a switch.
	if len(last) != 100 || len(k.List()) != 100 {
		t.Fatalf("last OnChange snapshot has %d switches, want 100 (set has %d)", len(last), len(k.List()))
	}
}

func TestScrubNoteMasksSecretsThatStraddleTheLimit(t *testing.T) {
	// Assembled from parts so the fixture is not itself a key block in source.
	armor := func(kind string) string { return "-----" + kind + " RSA PRIVATE" + " KEY-----" }
	pem := armor("BEGIN") + "\n" + strings.Repeat("MIIEowIBAAKCAQEA0Z3VS5JJcds3xfn/ygWyF8PbnGy0AK7W\n", 60) + armor("END")
	if len(pem) <= MaxNoteLength {
		t.Fatalf("test key is %d bytes, must exceed MaxNoteLength", len(pem))
	}
	out, n := ScrubNote("key follows\n" + pem + "\nend")
	if strings.Contains(out, "MIIEowIBAAKCAQEA") || n == 0 {
		t.Fatalf("private key survived truncation (n=%d): %q", n, out)
	}
	if !strings.Contains(out, "<redacted:") {
		t.Fatalf("no marker: %q", out)
	}
	tok := "ghp_" + strings.Repeat("c", 36)
	out, _ = ScrubNote(strings.Repeat("x", MaxNoteLength-10) + tok)
	if strings.Contains(out, "ghp_c") {
		t.Fatalf("token at the limit survived: %q", out[len(out)-60:])
	}
	// Truncation never splits a rune.
	out, _ = ScrubNote(strings.Repeat("€", MaxNoteLength)) // 3-byte rune: byte 2000 is mid-rune
	if want := MaxNoteLength - MaxNoteLength%3; !utf8.ValidString(out) || len(out) != want {
		t.Fatalf("len = %d valid=%v", len(out), utf8.ValidString(out))
	}
}

func TestFromRegistryTier(t *testing.T) {
	for in, want := range map[string]Tier{"newcomer": TierNewcomer, "Contributor": TierContributor, "trusted": TierMaintainerSponsored, "merger": TierMaintainerSponsored, "advisor": TierMaintainerSponsored, "maintainer-sponsored": TierMaintainerSponsored} {
		if got, ok := FromRegistryTier(in); got != want || !ok {
			t.Fatalf("FromRegistryTier(%q) = %s ok=%v, want %s", in, got, ok, want)
		}
	}
	if got, ok := FromRegistryTier("owner"); got != TierNewcomer || ok {
		t.Fatalf("unknown registry tier = %s ok=%v, want newcomer fallback", got, ok)
	}
	// revoked is terminal: it must never fall through to an access-granting tier.
	for _, in := range []string{"revoked", " Revoked "} {
		if got, ok := FromRegistryTier(in); got != TierRevoked || !ok {
			t.Fatalf("FromRegistryTier(%q) = %s ok=%v, want revoked", in, got, ok)
		}
	}
	if _, err := ParseTier("revoked"); err == nil {
		t.Fatal("ParseTier must not accept revoked as a ladder tier")
	}
	if TierRevoked.Rank() != 0 || TierRevoked.MayClaimSensitive() || TierRevoked.AtLeast(TierNewcomer) {
		t.Fatal("revoked must rank below every ladder tier")
	}
}
