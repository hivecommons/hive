package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#25982: the hive's Clanker agents ran under the owner's own
// login, so a relay's claim arrived as Holder=<owner login>. The claim gate
// read every signal the owner had made (the assignment, the claim comment,
// the hand-applied hive/claimed-by-human) as the relay's own and admitted it:
// on #25951 the ledger recorded `kind=contributor who=<owner>` on an issue the
// owner had claimed by hand twelve minutes earlier, and the relay opened a
// second PR.

const (
	ownerLogin        = "andy"
	ownerSessionID    = "c-andy#litellm"
	ownerLabelledAt   = "2026-12-22T03:25:19Z"
	ownerAppBotLogin  = "hive-app[bot]"
	ownerLabelledJSON = `{"event":"labeled","label":{"name":"hive/claimed-by-human"},"actor":{"login":"andy"},"created_at":"2026-12-22T03:25:19Z"}`
)

// ownerAssignedAgo is the owner's self-assignment of the issue, aged by the
// given duration from now. Since hivecommons/hive#26367 a self-assignment is
// the person claiming and holds a session under the owner's login for 24
// hours, so a test that pins another signal must place the assignment inside
// or past that bound deliberately.
func ownerAssignedAgo(age time.Duration) string {
	at := time.Now().Add(-age).UTC().Format(time.RFC3339)
	return fmt.Sprintf(`{"event":"assigned","assignee":{"login":"andy"},"actor":{"login":"andy"},"created_at":%q}`, at)
}

// ownerSessionRequest is a relay session's fresh claim under the owner's
// login, as the contribute hub records it.
func ownerSessionRequest() claims.Request {
	return claims.Request{Repo: "o/r", Issue: 5, Holder: ownerLogin, HolderID: ownerSessionID, Kind: claims.KindContributor, Session: "litellm"}
}

// appClient is a client for the forge with the hive's App identity
// installed: the hive labels its own claims as the App, so a label by a
// person's login was applied by hand.
func appClient(t *testing.T, in forgeClaimIssue) *github.Client {
	t.Helper()
	client := github.NewClientForTest(forgeClaimServer(t, in).URL, "o", []string{"r"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	client.SetAppBotLogin(ownerAppBotLogin)
	return client
}

func TestOwnerLoginSession_HandAppliedHumanClaimLabelRefusesItsClaim(t *testing.T) {
	claimed := forgeClaimIssue{
		assignees: []string{ownerLogin},
		labels:    []string{claims.ClaimedByHumanLabel},
		// #25951's assignment was three minutes before the label; it is aged
		// past the self-assignment bound (#26367) so the label is the refusal
		// reason under test, and the session is admitted once the label's
		// claim is released below.
		timeline: []string{ownerAssignedAgo(25 * time.Hour), ownerLabelledJSON},
		comments: []string{`{"user":{"login":"andy"},"author_association":"OWNER","body":"Claimed by andy (assigned). Work in progress.","created_at":"2026-12-22T03:25:17Z"}`},
		write:    map[string]string{ownerLogin: "admin"},
	}
	client := appClient(t, claimed)
	ledger := testClaimsLedger(t)
	installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, nil, nil, nil)

	res, err := ledger.Claim(ownerSessionRequest())
	if err != nil || res.Outcome != claims.OutcomeRefused {
		t.Fatalf("owner-login session claim = %+v, %v; want refused", res, err)
	}
	if want := claims.HumanClaimReason(claims.ClaimedByHumanLabel+" label", ownerLogin); res.Reason != want {
		t.Fatalf("refusal reason = %q, want %q", res.Reason, want)
	}
	// The person's claim is recorded against the person, as a human claim
	// dated by the label, never as the session's contributor claim.
	c, ok := ledger.Lookup("o/r", 5)
	if !ok || c.Kind != claims.KindHuman || c.Holder != ownerLogin || c.HolderID != "" {
		t.Fatalf("ledger = %+v (held=%v), want the owner's KindHuman claim", c, ok)
	}
	if want, _ := time.Parse(time.RFC3339, ownerLabelledAt); !c.ClaimedAt.Equal(want) {
		t.Fatalf("ledger ClaimedAt = %v, want the label's time %v", c.ClaimedAt, want)
	}
	// Every later attempt by the session, and by one of the hive's own
	// agents, is refused by the recorded claim with a reason that names
	// the person.
	for name, req := range map[string]claims.Request{
		"the same session again": ownerSessionRequest(),
		"a hive agent":           {Repo: "o/r", Issue: 5, Holder: "scanner", HolderID: "scanner", Kind: claims.KindAgent},
	} {
		res, err := ledger.Claim(req)
		if err != nil || res.Outcome != claims.OutcomeRefused {
			t.Fatalf("%s: claim = %+v, %v; want refused", name, res, err)
		}
		if login, human := claims.ParseHumanClaimReason(res.Reason); !human || login != ownerLogin {
			t.Fatalf("%s: refusal reason = %q, want a human-claim reason naming %s", name, res.Reason, ownerLogin)
		}
	}

	// Releasing is explicit: the owner takes the label off and the claim is
	// released (the stage sweep's release hook; here the ledger call it
	// makes). The session is then admitted like any other.
	released := claimed
	released.labels = nil
	released.timeline = append(released.timeline,
		`{"event":"unlabeled","label":{"name":"hive/claimed-by-human"},"actor":{"login":"andy"},"created_at":"2026-12-22T05:00:00Z"}`)
	released.comments = nil
	client = appClient(t, released)
	_, release := humanClaimLabelHooks(func() *claims.Ledger { return ledger }, nil)
	removedAt, _ := time.Parse(time.RFC3339, "2026-12-22T05:00:00Z")
	if !release("o/r", 5, ownerLogin, removedAt) {
		t.Fatal("the holder removing the label did not release their claim")
	}
	res, err = ledger.Claim(ownerSessionRequest())
	if err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("session claim after the release = %+v, %v; want claimed", res, err)
	}
	if c, ok := ledger.Lookup("o/r", 5); !ok || c.Kind != claims.KindContributor || c.HolderID != ownerSessionID || c.Session != "litellm" {
		t.Fatalf("ledger after the release = %+v (held=%v), want the session's own claim recorded against its instance", c, ok)
	}
}

// Without the marker, what holds an owner-login session is what #26367 made
// of the assignment: the login's own comment never counts against it, and a
// self-assignment is the person claiming — it refuses the session for 24
// hours, and past that bound the session is admitted as before.
func TestOwnerLoginSession_WithoutMarker(t *testing.T) {
	t.Run("a fresh self-assignment refuses the session", func(t *testing.T) {
		client := appClient(t, forgeClaimIssue{
			assignees: []string{ownerLogin},
			timeline:  []string{ownerAssignedAgo(time.Hour)},
			comments:  []string{`{"user":{"login":"andy"},"author_association":"OWNER","body":"Claimed; fix in progress.","created_at":"2026-12-22T03:25:17Z"}`},
			write:     map[string]string{ownerLogin: "admin"},
		})
		ledger := testClaimsLedger(t)
		installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, nil, nil, nil)

		res, err := ledger.Claim(ownerSessionRequest())
		if err != nil || res.Outcome != claims.OutcomeRefused {
			t.Fatalf("owner-login session claim on the owner's fresh self-assignment = %+v, %v; want refused", res, err)
		}
		if want := claims.HumanClaimAssignedReason(ownerLogin, ownerLogin); res.Reason != want {
			t.Fatalf("refusal reason = %q, want %q", res.Reason, want)
		}
		// The refusal records the person's claim, never the session's.
		if c, ok := ledger.Lookup("o/r", 5); !ok || c.Kind != claims.KindHuman || c.Holder != ownerLogin || c.HolderID != "" {
			t.Fatalf("ledger = %+v (held=%v), want the owner's KindHuman claim", c, ok)
		}
	})
	t.Run("past the bound the session is admitted as before", func(t *testing.T) {
		client := appClient(t, forgeClaimIssue{
			assignees: []string{ownerLogin},
			timeline:  []string{ownerAssignedAgo(25 * time.Hour)},
			comments:  []string{`{"user":{"login":"andy"},"author_association":"OWNER","body":"Claimed; fix in progress.","created_at":"2026-12-22T03:25:17Z"}`},
			write:     map[string]string{ownerLogin: "admin"},
		})
		ledger := testClaimsLedger(t)
		installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, nil, nil, nil)

		res, err := ledger.Claim(ownerSessionRequest())
		if err != nil || res.Outcome != claims.OutcomeClaimed {
			t.Fatalf("owner-login session claim past the self-assignment bound = %+v, %v; want claimed", res, err)
		}
		if c, ok := ledger.Lookup("o/r", 5); !ok || c.Kind != claims.KindContributor || c.HolderID != ownerSessionID {
			t.Fatalf("ledger = %+v (held=%v), want the session's contributor claim", c, ok)
		}
	})
}

// The label the hive's App wrote for the session's own claim is the ledger
// speaking: the session's renewal is not refused by it.
func TestOwnerLoginSession_HiveAppliedLabelDoesNotRefuseTheRenewal(t *testing.T) {
	client := appClient(t, forgeClaimIssue{
		labels:   []string{claims.ClaimedByHumanLabel},
		timeline: []string{`{"event":"labeled","label":{"name":"hive/claimed-by-human"},"actor":{"login":"hive-app[bot]"},"created_at":"2026-12-22T03:37:48Z"}`},
	})
	ledger := testClaimsLedger(t)
	installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, nil, nil, nil)

	if res, err := ledger.Claim(ownerSessionRequest()); err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("fresh claim = %+v, %v; want claimed", res, err)
	}
	if res, err := ledger.Claim(ownerSessionRequest()); err != nil || res.Outcome != claims.OutcomeRenewed {
		t.Fatalf("renewal = %+v, %v; want renewed", res, err)
	}
}

// Another login's assignment refuses the owner-login session as it always
// refused any contributor.
func TestOwnerLoginSession_AnotherLoginsAssignmentStillRefuses(t *testing.T) {
	client := appClient(t, forgeClaimIssue{
		assignees: []string{"carol"},
		timeline:  []string{`{"event":"assigned","assignee":{"login":"carol"},"actor":{"login":"carol"},"created_at":"2026-12-22T03:22:11Z"}`},
		write:     map[string]string{"carol": "write"},
	})
	ledger := testClaimsLedger(t)
	installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, nil, nil, nil)

	res, err := ledger.Claim(ownerSessionRequest())
	if err != nil || res.Outcome != claims.OutcomeRefused || res.Reason != claims.HumanClaimReason("assigned", "carol") {
		t.Fatalf("claim against carol's assignment = %+v, %v; want refused for her assignment", res, err)
	}
	if c, ok := ledger.Lookup("o/r", 5); !ok || c.Kind != claims.KindHuman || c.Holder != "carol" {
		t.Fatalf("ledger = %+v (held=%v), want carol's KindHuman claim", c, ok)
	}
}

// A person's claim made in the ledger (dashboard, hivectl claim) under the
// same login refuses the session with a reason that names the person.
func TestOwnerLoginSession_LedgerHumanClaimOfTheSameLoginRefuses(t *testing.T) {
	client := appClient(t, forgeClaimIssue{})
	ledger := testClaimsLedger(t)
	installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, nil, nil, nil)
	client.SetIssueClaimLedger(ledgerClaimLookup(func() *claims.Ledger { return ledger }))
	if _, err := ledger.Claim(claims.Request{Repo: "o/r", Issue: 5, Holder: ownerLogin, Kind: claims.KindHuman}); err != nil {
		t.Fatal(err)
	}
	res, err := ledger.Claim(ownerSessionRequest())
	if err != nil || res.Outcome != claims.OutcomeRefused {
		t.Fatalf("session claim against the owner's ledger claim = %+v, %v; want refused", res, err)
	}
	if want := claims.HumanClaimReason("claimed in the ledger", ownerLogin); res.Reason != want {
		t.Fatalf("refusal reason = %q, want %q", res.Reason, want)
	}
	if c, ok := ledger.Lookup("o/r", 5); !ok || c.Kind != claims.KindHuman {
		t.Fatalf("ledger = %+v (held=%v), want the owner's human claim untouched", c, ok)
	}
}

// The duplicate-PR guard acts before work starts and does not look at whose
// login opened the PR: an open pull request closing the issue refuses a fresh
// session claim even when the PR's author is the session's own login.
func TestOwnerLoginSession_OpenClosingPRFromTheSameLoginRefusesDispatch(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/pulls":
			fmt.Fprint(w, `[{"number":25957,"state":"open","title":"fix","body":"Fixes #5","html_url":"https://github.com/o/r/pull/25957","created_at":"2026-12-22T03:38:01Z","user":{"login":"andy","type":"User"}}]`)
		case r.URL.Path == "/repos/o/r/issues/5":
			fmt.Fprint(w, `{"number":5,"state":"open","labels":[{"name":"bug"}]}`)
		case r.URL.Path == "/repos/o/r/issues/5/labels", r.URL.Path == "/repos/o/r/labels":
			fmt.Fprint(w, `[]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer api.Close()
	client := github.NewClientForTest(api.URL, "o", []string{"r"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	client.SetAppBotLogin(ownerAppBotLogin)
	ledger := testClaimsLedger(t)
	installClaimAdmissionCheck(context.Background(), ledger, func() *github.Client { return client }, nil, nil, nil)

	res, err := ledger.Claim(ownerSessionRequest())
	if err != nil || res.Outcome != claims.OutcomeRefused || res.Reason != github.ClaimBlockReasonOpenPRPrefix+"25957" {
		t.Fatalf("fresh session claim = %+v, %v; want refused by the open PR from its own login", res, err)
	}
	if _, held := ledger.Lookup("o/r", 5); held {
		t.Fatal("a refused dispatch must record no claim")
	}
}

func TestHandLabelClaimLapsed(t *testing.T) {
	cfg := &config.Config{}
	ttl, _, _, _ := cfg.Governor.Claims.EffectiveTTLs()
	if ttl <= 0 {
		t.Fatalf("human claim TTL = %v, want a positive default", ttl)
	}
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	label := func(age time.Duration) github.HumanClaim {
		return github.HumanClaim{Reason: claims.HumanClaimReason("hive/claimed-by-human label", ownerLogin), At: now.Add(-age), Forge: true, Label: true}
	}
	if handLabelClaimLapsed(cfg, label(ttl-time.Second), now) {
		t.Fatal("a label younger than the human claim TTL lapsed")
	}
	if !handLabelClaimLapsed(cfg, label(ttl), now) {
		t.Fatal("a label exactly one TTL old must have lapsed")
	}
	if !handLabelClaimLapsed(cfg, label(ttl+time.Hour), now) {
		t.Fatal("a label older than the TTL must have lapsed")
	}
	// Only the label is bounded here: an assignment stands until it is
	// removed, and an undated label or a missing config is never judged.
	assigned := label(ttl + time.Hour)
	assigned.Label = false
	if handLabelClaimLapsed(cfg, assigned, now) {
		t.Fatal("an assignment must not lapse by the label rule")
	}
	undated := label(0)
	undated.At = time.Time{}
	if handLabelClaimLapsed(cfg, undated, now) || handLabelClaimLapsed(nil, label(ttl+time.Hour), now) {
		t.Fatal("an undated label or a missing config must not be judged lapsed")
	}
}

// A lapsed hand-applied label is no claim at the gate: the session is
// admitted and nothing is recorded for the person.
func TestOwnerLoginSession_LapsedHandLabelDoesNotRefuse(t *testing.T) {
	old := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339)
	client := appClient(t, forgeClaimIssue{
		labels:   []string{claims.ClaimedByHumanLabel},
		timeline: []string{fmt.Sprintf(`{"event":"labeled","label":{"name":"hive/claimed-by-human"},"actor":{"login":"andy"},"created_at":%q}`, old)},
		write:    map[string]string{ownerLogin: "admin"},
	})
	for name, req := range map[string]claims.Request{
		"session": ownerSessionRequest(),
		"agent":   {Repo: "o/r", Issue: 5, Holder: "scanner", HolderID: "scanner", Kind: claims.KindAgent},
	} {
		t.Run(name, func(t *testing.T) {
			l := testClaimsLedger(t)
			installClaimAdmissionCheck(context.Background(), l, func() *github.Client { return client }, &config.Config{}, nil, nil)
			res, err := l.Claim(req)
			if err != nil || res.Outcome != claims.OutcomeClaimed {
				t.Fatalf("claim against a lapsed label = %+v, %v; want claimed", res, err)
			}
			if c, _ := l.Lookup("o/r", 5); c.Kind == claims.KindHuman {
				t.Fatalf("a lapsed label was recorded as a person's claim: %+v", c)
			}
		})
	}
}

func TestHumanClaimLabelHooks_Record(t *testing.T) {
	cfg := &config.Config{}
	labelledAt := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Second)
	fresh := github.HumanClaim{Reason: claims.HumanClaimReason("hive/claimed-by-human label", ownerLogin), At: labelledAt, Forge: true, Label: true}

	ledger := testClaimsLedger(t)
	record, _ := humanClaimLabelHooks(func() *claims.Ledger { return ledger }, cfg)
	if !record("o/r", 5, fresh) {
		t.Fatal("a fresh hand-applied label was not recorded")
	}
	c, ok := ledger.Lookup("o/r", 5)
	if !ok || c.Kind != claims.KindHuman || c.Holder != ownerLogin || !c.ClaimedAt.Equal(labelledAt) {
		t.Fatalf("ledger = %+v (held=%v), want the labeler's human claim dated by the label", c, ok)
	}
	// One application of the label is one TTL from when it was applied, not
	// from when the sweep recorded it.
	ttl, _, _, _ := cfg.Governor.Claims.EffectiveTTLs()
	if off := c.ExpiresAt.Sub(labelledAt.Add(ttl)).Abs(); off > time.Minute {
		t.Fatalf("ExpiresAt = %v, want one human TTL after the label at %v", c.ExpiresAt, labelledAt.Add(ttl))
	}
	// Recorded already: the label stands and the claim is left as it is.
	if !record("o/r", 5, fresh) {
		t.Fatal("a label whose claim is already held must be kept")
	}
	if again, _ := ledger.Lookup("o/r", 5); !again.ExpiresAt.Equal(c.ExpiresAt) {
		t.Fatalf("a second sweep renewed the claim: %v -> %v", c.ExpiresAt, again.ExpiresAt)
	}

	// A lapsed label, a signal that is not a forge claim, an unparseable
	// reason and a missing ledger all record nothing and let the label go.
	lapsed := fresh
	lapsed.At = time.Now().Add(-ttl - time.Minute)
	notForge := fresh
	notForge.Forge = false
	noLogin := fresh
	noLogin.Reason = "hive claim: scanner"
	for name, claim := range map[string]github.HumanClaim{"lapsed": lapsed, "not a forge signal": notForge, "no person named": noLogin} {
		empty := testClaimsLedger(t)
		rec, _ := humanClaimLabelHooks(func() *claims.Ledger { return empty }, cfg)
		if rec("o/r", 6, claim) {
			t.Fatalf("%s: recorded", name)
		}
		if _, held := empty.Lookup("o/r", 6); held {
			t.Fatalf("%s: a claim landed in the ledger", name)
		}
	}
	noLedger, noLedgerRelease := humanClaimLabelHooks(func() *claims.Ledger { return nil }, cfg)
	if noLedger("o/r", 7, fresh) || noLedgerRelease("o/r", 7, ownerLogin, time.Now()) {
		t.Fatal("hooks acted with no ledger")
	}
}

// A ledger write failure must not cost the person their only claim signal:
// the label stays and the next sweep tries again.
func TestHumanClaimLabelHooks_RecordKeepsLabelWhenLedgerWriteFails(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ledger")
	ledger, err := claims.New(filepath.Join(dir, "claims.json"), claims.DefaultPolicy(), claims.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	// A file where the ledger's directory belongs fails every write.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Claim(claims.Request{Repo: "o/r", Issue: 6, Holder: "someone", Kind: claims.KindHuman}); err == nil {
		t.Fatal("fixture: the ledger write did not fail")
	}
	record, _ := humanClaimLabelHooks(func() *claims.Ledger { return ledger }, &config.Config{})
	label := github.HumanClaim{Reason: claims.HumanClaimReason("hive/claimed-by-human label", ownerLogin), At: time.Now().Add(-time.Minute), Forge: true, Label: true}
	if !record("o/r", 5, label) {
		t.Fatal("the label was given up although its claim was never recorded")
	}
}

func TestHumanClaimLabelHooks_Release(t *testing.T) {
	cfg := &config.Config{}
	cfg.Dashboard.AuthorizedUsers = []string{"boss:owner"}
	claimedAt := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	after := claimedAt.Add(30 * time.Minute)

	hold := func(t *testing.T, kind claims.Kind) (*claims.Ledger, func(string, int, string, time.Time) bool, *[]string) {
		t.Helper()
		ledger := testClaimsLedger(t)
		var reasons []string
		ledger.SetHooks(claims.Hooks{
			OnReleased:      func(_ claims.Claim, reason string) { reasons = append(reasons, reason) },
			OnOwnerOverride: func(_ claims.Claim, actor, _ string) { reasons = append(reasons, "override:"+actor) },
		})
		if _, err := ledger.Claim(claims.Request{Repo: "o/r", Issue: 5, Holder: ownerLogin, HolderID: "h", Kind: kind, ClaimedAt: claimedAt}); err != nil {
			t.Fatal(err)
		}
		_, release := humanClaimLabelHooks(func() *claims.Ledger { return ledger }, cfg)
		return ledger, release, &reasons
	}

	t.Run("the holder removes their own label", func(t *testing.T) {
		ledger, release, reasons := hold(t, claims.KindHuman)
		if !release("o/r", 5, "Andy", after) {
			t.Fatal("the holder's removal did not release their claim")
		}
		if _, held := ledger.Lookup("o/r", 5); held {
			t.Fatal("the claim is still held")
		}
		want := claims.HumanClaimLabelRemovedReason("Andy")
		if len(*reasons) == 0 || (*reasons)[0] != want {
			t.Fatalf("release reasons = %v, want %q", *reasons, want)
		}
		if _, human := claims.ParseHumanClaimReason(want); human {
			t.Fatalf("release reason %q must not read as a person's claim: it would yank a contributor", want)
		}
	})
	t.Run("a hive owner removes someone's label", func(t *testing.T) {
		ledger, release, reasons := hold(t, claims.KindHuman)
		if !release("o/r", 5, "boss", after) {
			t.Fatal("a hive owner's removal did not release the claim")
		}
		if _, held := ledger.Lookup("o/r", 5); held {
			t.Fatal("the claim is still held")
		}
		if !strings.Contains(strings.Join(*reasons, "|"), "override:boss") {
			t.Fatalf("owner override not audited with the owner as actor: %v", *reasons)
		}
	})
	t.Run("anyone else's removal releases nothing", func(t *testing.T) {
		ledger, release, _ := hold(t, claims.KindHuman)
		if release("o/r", 5, "mallory", after) || release("o/r", 5, " ", after) {
			t.Fatal("a stranger's removal released the claim")
		}
		if _, held := ledger.Lookup("o/r", 5); !held {
			t.Fatal("the claim was dropped")
		}
	})
	t.Run("a removal from before the claim began releases nothing", func(t *testing.T) {
		ledger, release, _ := hold(t, claims.KindHuman)
		if release("o/r", 5, ownerLogin, claimedAt) || release("o/r", 5, ownerLogin, claimedAt.Add(-time.Minute)) {
			t.Fatal("an older removal released the claim")
		}
		if _, held := ledger.Lookup("o/r", 5); !held {
			t.Fatal("the claim was dropped")
		}
	})
	t.Run("an agent session's claim is not released by a label", func(t *testing.T) {
		ledger, release, _ := hold(t, claims.KindContributor)
		if release("o/r", 5, ownerLogin, time.Now().Add(time.Minute)) {
			t.Fatal("a contributor claim was released by a label removal")
		}
		if _, held := ledger.Lookup("o/r", 5); !held {
			t.Fatal("the contributor claim was dropped")
		}
	})
	t.Run("no claim to release", func(t *testing.T) {
		_, release, _ := hold(t, claims.KindHuman)
		if release("o/r", 99, ownerLogin, after) {
			t.Fatal("released a claim that does not exist")
		}
	})
	t.Run("no hive owner configured", func(t *testing.T) {
		ledger := testClaimsLedger(t)
		if _, err := ledger.Claim(claims.Request{Repo: "o/r", Issue: 5, Holder: ownerLogin, Kind: claims.KindHuman, ClaimedAt: claimedAt}); err != nil {
			t.Fatal(err)
		}
		_, release := humanClaimLabelHooks(func() *claims.Ledger { return ledger }, &config.Config{})
		if release("o/r", 5, "boss", after) {
			t.Fatal("a non-holder released the claim on a hive that names no owner")
		}
	})
}

// The label reconciler finds a person's claim under either repo spelling the
// ledger's writers use (HasLiveIssueClaim tries both); the hooks it hands
// that claim to must read the same claim back, or a label a person took off
// by hand would release nothing and the claim would run to its TTL
// (hivecommons/hive#25982).
func TestHumanClaimLabelHooks_RepoSpelling(t *testing.T) {
	cfg := &config.Config{}
	cfg.Project.Org = "o"
	claimedAt := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	after := claimedAt.Add(30 * time.Minute)
	label := github.HumanClaim{Reason: claims.HumanClaimReason("hive/claimed-by-human label", ownerLogin), At: claimedAt, Forge: true, Label: true}

	t.Run("release finds a claim keyed by the bare repo name", func(t *testing.T) {
		ledger := testClaimsLedger(t)
		if _, err := ledger.Claim(claims.Request{Repo: "r", Issue: 5, Holder: ownerLogin, Kind: claims.KindHuman, ClaimedAt: claimedAt}); err != nil {
			t.Fatal(err)
		}
		_, release := humanClaimLabelHooks(func() *claims.Ledger { return ledger }, cfg)
		if !release("o/r", 5, ownerLogin, after) {
			t.Fatal("the holder's removal did not release a claim keyed by the bare repo name")
		}
		if _, held := ledger.Lookup("r", 5); held {
			t.Fatal("the claim is still held under the key it was keyed by")
		}
	})
	t.Run("release finds a claim keyed qualified when asked bare", func(t *testing.T) {
		ledger := testClaimsLedger(t)
		if _, err := ledger.Claim(claims.Request{Repo: "o/r", Issue: 5, Holder: ownerLogin, Kind: claims.KindHuman, ClaimedAt: claimedAt}); err != nil {
			t.Fatal(err)
		}
		_, release := humanClaimLabelHooks(func() *claims.Ledger { return ledger }, cfg)
		if !release("r", 5, ownerLogin, after) {
			t.Fatal("the holder's removal did not release a claim keyed by the qualified repo name")
		}
		if _, held := ledger.Lookup("o/r", 5); held {
			t.Fatal("the claim is still held")
		}
	})
	t.Run("record does not duplicate a claim held under the other spelling", func(t *testing.T) {
		ledger := testClaimsLedger(t)
		if _, err := ledger.Claim(claims.Request{Repo: "r", Issue: 5, Holder: ownerLogin, Kind: claims.KindHuman, ClaimedAt: claimedAt}); err != nil {
			t.Fatal(err)
		}
		record, _ := humanClaimLabelHooks(func() *claims.Ledger { return ledger }, cfg)
		if !record("o/r", 5, label) {
			t.Fatal("a label whose claim is held under the other spelling must be kept")
		}
		if _, held := ledger.Lookup("o/r", 5); held {
			t.Fatal("the claim was recorded a second time under the other spelling")
		}
	})
}

func TestOwnerHandOpenedPR(t *testing.T) {
	isOwner := func(login string) bool { return strings.EqualFold(login, ownerLogin) }
	for name, tc := range map[string]struct {
		isOwner func(string) bool
		author  string
		marked  bool
		want    bool
	}{
		"owner's hand-opened PR":          {isOwner, ownerLogin, false, true},
		"owner-login agent's marked PR":   {isOwner, ownerLogin, true, false},
		"another contributor's unmarked":  {isOwner, "karibhou", false, false},
		"hive names no owner":             {nil, ownerLogin, false, false},
		"another contributor's marked PR": {isOwner, "karibhou", true, false},
	} {
		if got := ownerHandOpenedPR(tc.isOwner, tc.author, tc.marked); got != tc.want {
			t.Errorf("%s: ownerHandOpenedPR = %v, want %v", name, got, tc.want)
		}
	}
}

// A person's claim ended by hand stays ended while its old label or assignment
// is still on the issue, under either spelling of the repository
// (hivecommons/hive#26654). A newer label is a new claim.
func TestHumanClaimLabelHooks_AReleasedClaimStaysReleased(t *testing.T) {
	cfg := &config.Config{}
	cfg.Project.Org = "o"
	ledger := testClaimsLedger(t)
	record, release := humanClaimLabelHooks(func() *claims.Ledger { return ledger }, cfg)
	label := github.HumanClaim{Reason: claims.HumanClaimReason("hive/claimed-by-human label", ownerLogin), At: time.Now().Add(-10 * time.Minute), Forge: true, Label: true}
	if !record("r", 5, label) {
		t.Fatal("fixture: the label was not recorded")
	}
	if !release("o/r", 5, ownerLogin, time.Now()) {
		t.Fatal("fixture: the holder's own removal released nothing")
	}
	assigned := github.HumanClaim{Reason: claims.HumanClaimAssignedReason(ownerLogin, ownerLogin), At: label.At, Forge: true}
	if record("o/r", 5, label) || !handedBackForgeClaim(ledger, cfg, "o/r", 5, assigned) {
		t.Fatal("a claim released by hand came back")
	}
	label.At = time.Now().Add(time.Second)
	if !record("o/r", 5, label) {
		t.Fatal("a new label must claim again")
	}
}
