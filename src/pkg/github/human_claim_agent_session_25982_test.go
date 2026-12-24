package github

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/issueclaim"
)

// hivecommons/hive#25982: on a hive whose Clanker agents run under the
// owner's own login, the owner's claim and an agent session's claim carry one
// login. These tests pin what tells them apart: the explicit human-claim
// marker (hive/claimed-by-human applied by hand, or a person's ledger claim).

const (
	sessionOwner     = "andy"
	sessionAppBot    = "hive-app[bot]"
	sessionLabeledAt = "2026-12-22T03:25:19Z"
)

// sessionClaimForge is the forge state behind one issue (o/r#42): raw timeline
// events, the labels and assignees it wears, and who has write access.
type sessionClaimForge struct {
	assignees []string
	labels    []string
	timeline  []string
	write     map[string]string
	// timelineStatus, when set, fails the timeline read with that status.
	timelineStatus int
}

func sessionClaimServer(t *testing.T, in sessionClaimForge) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/issues/42":
			var as, ls []string
			for _, a := range in.assignees {
				as = append(as, fmt.Sprintf(`{"login":%q}`, a))
			}
			for _, l := range in.labels {
				ls = append(ls, fmt.Sprintf(`{"name":%q}`, l))
			}
			fmt.Fprintf(w, `{"number":42,"state":"open","assignees":[%s],"labels":[%s]}`, strings.Join(as, ","), strings.Join(ls, ","))
		case r.URL.Path == "/repos/o/r/issues/42/timeline":
			if in.timelineStatus != 0 {
				w.WriteHeader(in.timelineStatus)
				return
			}
			fmt.Fprintf(w, `[%s]`, strings.Join(in.timeline, ","))
		case r.URL.Path == "/repos/o/r/issues/42/comments":
			fmt.Fprint(w, `[]`)
		case strings.HasPrefix(r.URL.Path, "/repos/o/r/collaborators/") && strings.HasSuffix(r.URL.Path, "/permission"):
			login := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/o/r/collaborators/"), "/permission")
			perm := in.write[login]
			if perm == "" {
				perm = "read"
			}
			fmt.Fprintf(w, `{"permission":%q,"role_name":%q,"user":{"login":%q}}`, perm, perm, login)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func claimLabelEvent(event, actor, at string) string {
	return fmt.Sprintf(`{"event":%q,"label":{"name":"hive/claimed-by-human"},"actor":{"login":%q},"created_at":%q}`, event, actor, at)
}

func claimAssignEvent(assignee, actor string) string {
	return claimAssignEventAt(assignee, actor, time.Date(2026, 12, 22, 3, 22, 11, 0, time.UTC))
}

// claimAssignEventAt is claimAssignEvent with the event's time, so a test can
// place a self-assignment inside or past humanSelfAssignmentTTL
// (hivecommons/hive#26367).
func claimAssignEventAt(assignee, actor string, at time.Time) string {
	return fmt.Sprintf(`{"event":"assigned","assignee":{"login":%q},"actor":{"login":%q},"created_at":%q}`, assignee, actor, at.UTC().Format(time.RFC3339))
}

// sessionClient is a client with the hive's App identity installed, as on a
// hive that labels its claims as an App.
func sessionClient(t *testing.T, in sessionClaimForge) *Client {
	t.Helper()
	c := issueTestClient(t, sessionClaimServer(t, in).URL)
	c.SetAppBotLogin(sessionAppBot)
	return c
}

// ownerClaimedByHand is #25951's shape: the owner assigned the issue to
// themselves and applied hive/claimed-by-human by hand. The assignment is
// aged past humanSelfAssignmentTTL so the label is what holds here: since
// hivecommons/hive#26367 a fresh self-assignment is a claim in its own
// right and would mask the label's refusal reason.
func ownerClaimedByHand() sessionClaimForge {
	return sessionClaimForge{
		assignees: []string{sessionOwner},
		labels:    []string{claimedByHumanLabel},
		timeline: []string{
			claimAssignEventAt(sessionOwner, sessionOwner, time.Now().Add(-humanSelfAssignmentTTL-time.Hour)),
			claimLabelEvent("labeled", sessionOwner, sessionLabeledAt),
		},
		write: map[string]string{sessionOwner: "admin"},
	}
}

// An agent session under the owner's login is refused by the owner's
// hand-applied marker, and the claim says the label carries it. The person's
// own reader (adoption of their own PR) is unchanged: their own label is not
// a claim against them.
func TestAgentSessionHumanClaim_OwnLoginHandLabelHoldsTheSession(t *testing.T) {
	c := sessionClient(t, ownerClaimedByHand())
	got, err := c.IssueAgentSessionHumanClaim(context.Background(), "o/r", 42, sessionOwner)
	if err != nil {
		t.Fatalf("IssueAgentSessionHumanClaim: %v", err)
	}
	if want := claims.HumanClaimReason("hive/claimed-by-human label", sessionOwner); got.Reason != want {
		t.Fatalf("session reason = %q, want %q", got.Reason, want)
	}
	if !got.Label || !got.Forge {
		t.Fatalf("claim = %+v, want a forge claim carried by the label", got)
	}
	if want, _ := time.Parse(time.RFC3339, sessionLabeledAt); !got.At.Equal(want) {
		t.Fatalf("claim dated %v, want the label's time %v", got.At, want)
	}
	if login, ok := claims.ParseHumanClaimReason(got.Reason); !ok || login != sessionOwner {
		t.Fatalf("reason %q does not name the person holding the claim", got.Reason)
	}

	// The person's own read keeps the old meaning, and the two verdicts are
	// cached apart although they share one login.
	own, err := c.IssueHumanClaim(context.Background(), "o/r", 42, sessionOwner)
	if err != nil || own.Reason != "" {
		t.Fatalf("the person's own read = %+v, %v; want no claim against themselves", own, err)
	}
	again, err := c.IssueAgentSessionHumanClaim(context.Background(), "o/r", 42, sessionOwner)
	if err != nil || again.Reason != got.Reason {
		t.Fatalf("cached session read = %+v, %v; want %q", again, err, got.Reason)
	}
}

// Without the marker, only a self-assignment holds: a comment by the login,
// and an assignment someone else made of it (a maintainer handing the issue
// over), are still not a claim against that login's sessions, but since
// hivecommons/hive#26367 a self-assignment is the person claiming and holds a
// session under that login for humanSelfAssignmentTTL — past the bound the
// issue is work for the session again, because an assignment is standing
// state the owner may never clear.
func TestAgentSessionHumanClaim_WithoutMarkerOnlyASelfAssignmentHolds(t *testing.T) {
	t.Run("a fresh self-assignment holds the session", func(t *testing.T) {
		c := sessionClient(t, sessionClaimForge{
			assignees: []string{sessionOwner},
			timeline:  []string{claimAssignEventAt(sessionOwner, sessionOwner, time.Now().Add(-time.Hour))},
			write:     map[string]string{sessionOwner: "admin"},
		})
		got, err := c.IssueAgentSessionHumanClaim(context.Background(), "o/r", 42, sessionOwner)
		if err != nil || got.Reason != claims.HumanClaimAssignedReason(sessionOwner, sessionOwner) {
			t.Fatalf("session read = %+v, %v; want the owner's self-assignment claim", got, err)
		}
	})
	t.Run("a self-assignment past the bound holds nothing", func(t *testing.T) {
		c := sessionClient(t, sessionClaimForge{
			assignees: []string{sessionOwner},
			timeline:  []string{claimAssignEventAt(sessionOwner, sessionOwner, time.Now().Add(-humanSelfAssignmentTTL-time.Minute))},
			write:     map[string]string{sessionOwner: "admin"},
		})
		got, err := c.IssueAgentSessionHumanClaim(context.Background(), "o/r", 42, sessionOwner)
		if err != nil || got.Reason != "" {
			t.Fatalf("session read = %+v, %v; want no claim past the bound", got, err)
		}
	})
	t.Run("someone else's assignment of the login is a hand-off", func(t *testing.T) {
		c := sessionClient(t, sessionClaimForge{
			assignees: []string{sessionOwner},
			timeline:  []string{claimAssignEventAt(sessionOwner, "carol", time.Now().Add(-time.Hour))},
			write:     map[string]string{"carol": "admin"},
		})
		got, err := c.IssueAgentSessionHumanClaim(context.Background(), "o/r", 42, sessionOwner)
		if err != nil || got.Reason != "" {
			t.Fatalf("session read = %+v, %v; want no claim for a hand-off", got, err)
		}
	})
}

// Another login's assignment refuses the session exactly as it refuses any
// other holder.
func TestAgentSessionHumanClaim_AnotherLoginsAssignmentStillHolds(t *testing.T) {
	c := sessionClient(t, sessionClaimForge{
		assignees: []string{"carol"},
		timeline:  []string{claimAssignEvent("carol", "carol")},
		write:     map[string]string{"carol": "write"},
	})
	want := claims.HumanClaimReason("assigned", "carol")
	session, err := c.IssueAgentSessionHumanClaim(context.Background(), "o/r", 42, sessionOwner)
	if err != nil || session.Reason != want || session.Label {
		t.Fatalf("session read = %+v, %v; want %q, not a label claim", session, err, want)
	}
	plain, err := c.IssueHumanClaim(context.Background(), "o/r", 42, sessionOwner)
	if err != nil || plain.Reason != want {
		t.Fatalf("plain read = %+v, %v; want the same %q", plain, err, want)
	}
}

// The label only counts when a person with write access applied it: the
// hive's own App (the ledger speaking) and a triage-only login never do.
func TestAgentSessionHumanClaim_LabelNotByAnAuthorisedPersonIsNoClaim(t *testing.T) {
	cases := map[string]sessionClaimForge{
		"applied by the hive's App": {
			labels:   []string{claimedByHumanLabel},
			timeline: []string{claimLabelEvent("labeled", sessionAppBot, sessionLabeledAt)},
		},
		"applied by a login without write access": {
			labels:   []string{claimedByHumanLabel},
			timeline: []string{claimLabelEvent("labeled", sessionOwner, sessionLabeledAt)},
			write:    map[string]string{sessionOwner: "triage"},
		},
		"applied by hand, then removed": {
			timeline: []string{claimLabelEvent("labeled", sessionOwner, sessionLabeledAt), claimLabelEvent("unlabeled", sessionOwner, "2026-12-22T03:30:00Z")},
			write:    map[string]string{sessionOwner: "admin"},
		},
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			c := sessionClient(t, in)
			got, err := c.IssueAgentSessionHumanClaim(context.Background(), "o/r", 42, sessionOwner)
			if err != nil || got.Reason != "" {
				t.Fatalf("session read = %+v, %v; want no claim", got, err)
			}
			if hc, ok, err := c.HandAppliedHumanClaimLabel(context.Background(), "o/r", 42); err != nil || ok {
				t.Fatalf("HandAppliedHumanClaimLabel = %+v, %v, %v; want not by hand", hc, ok, err)
			}
		})
	}
}

// A hive with no App identity labels its claims under a person's token, so a
// label by the session's login cannot be told from the hive's own: the
// session keeps the old exemption and the sweep hooks see nothing by hand.
func TestAgentSessionHumanClaim_NoAppIdentityKeepsTheOldMeaning(t *testing.T) {
	in := ownerClaimedByHand()
	in.timeline = append(in.timeline, claimLabelEvent("unlabeled", sessionOwner, "2026-12-22T03:40:00Z"), claimLabelEvent("labeled", sessionOwner, "2026-12-22T03:41:00Z"))
	c := issueTestClient(t, sessionClaimServer(t, in).URL)
	got, err := c.IssueAgentSessionHumanClaim(context.Background(), "o/r", 42, sessionOwner)
	if err != nil || got.Reason != "" {
		t.Fatalf("session read with no App identity = %+v, %v; want no claim", got, err)
	}
	if _, ok, err := c.HandAppliedHumanClaimLabel(context.Background(), "o/r", 42); err != nil || ok {
		t.Fatalf("HandAppliedHumanClaimLabel with no App identity = %v, %v; want false", ok, err)
	}
	if by, _, err := c.HumanClaimLabelRemovedBy(context.Background(), "o/r", 42, time.Time{}); err != nil || by != "" {
		t.Fatalf("HumanClaimLabelRemovedBy with no App identity = %q, %v; want nobody", by, err)
	}
	// Another holder is still refused by the owner's signals, as before.
	other, err := c.IssueAgentSessionHumanClaim(context.Background(), "o/r", 42, "karibhou")
	if login, ok := claims.ParseHumanClaimReason(other.Reason); err != nil || !ok || login != sessionOwner {
		t.Fatalf("another holder's read = %+v, %v; want the owner's claim", other, err)
	}
}

// A person's claim in the ledger (dashboard, hivectl, a recorded forge
// signal) refuses a session under the same login; that login's own
// contributor or agent claim is its own and refuses nothing.
func TestAgentSessionHumanClaim_LedgerClaimOfTheSameLogin(t *testing.T) {
	for kind, wantSession := range map[string]string{
		string(claims.KindHuman):       claims.HumanClaimReason("claimed in the ledger", sessionOwner),
		string(claims.KindContributor): "",
		string(claims.KindAgent):       "",
	} {
		t.Run(kind, func(t *testing.T) {
			c := sessionClient(t, sessionClaimForge{})
			c.SetIssueClaimLedger(func(string, int) (issueclaim.Claim, bool) {
				return issueclaim.Claim{Identity: sessionOwner, Kind: kind, ExpiresAt: time.Now().Add(time.Hour), Source: issueclaim.SourceLease}, true
			})
			session, err := c.IssueAgentSessionHumanClaim(context.Background(), "o/r", 42, sessionOwner)
			if err != nil || session.Reason != wantSession {
				t.Fatalf("session read = %+v, %v; want %q", session, err, wantSession)
			}
			if session.Forge || session.Label {
				t.Fatalf("a ledger claim must not read as a forge signal: %+v", session)
			}
			// The person's own read never counts their own ledger claim.
			plain, err := c.IssueHumanClaim(context.Background(), "o/r", 42, sessionOwner)
			if err != nil || plain.Reason != "" {
				t.Fatalf("plain read = %+v, %v; want no claim", plain, err)
			}
		})
	}
}

func TestHandAppliedHumanClaimLabel_ByAMaintainer(t *testing.T) {
	c := sessionClient(t, ownerClaimedByHand())
	hc, ok, err := c.HandAppliedHumanClaimLabel(context.Background(), "o/r", 42)
	if err != nil || !ok {
		t.Fatalf("HandAppliedHumanClaimLabel = %+v, %v, %v; want the owner's claim", hc, ok, err)
	}
	if login, parsed := claims.ParseHumanClaimReason(hc.Reason); !parsed || login != sessionOwner || !hc.Label || !hc.Forge || hc.At.IsZero() {
		t.Fatalf("claim = %+v, want a dated label claim naming %s", hc, sessionOwner)
	}
	// A failed timeline read is an error, never "not by hand".
	failing := sessionClient(t, sessionClaimForge{timelineStatus: http.StatusInternalServerError})
	if _, ok, err := failing.HandAppliedHumanClaimLabel(context.Background(), "o/r", 42); err == nil || ok {
		t.Fatalf("failed timeline read = %v, %v; want an error", ok, err)
	}
	if _, _, err := failing.HumanClaimLabelRemovedBy(context.Background(), "o/r", 42, time.Time{}); err == nil {
		t.Fatal("failed timeline read must be an error for the removal reader too")
	}
	if _, _, err := (*Client)(nil).HandAppliedHumanClaimLabel(context.Background(), "o/r", 42); err == nil {
		t.Fatal("nil client must be an error")
	}
	if _, _, err := (*Client)(nil).HumanClaimLabelRemovedBy(context.Background(), "o/r", 42, time.Time{}); err == nil {
		t.Fatal("nil client must be an error")
	}
}

func TestHumanClaimLabelRemovedBy(t *testing.T) {
	removedAt, _ := time.Parse(time.RFC3339, "2026-12-22T05:00:00Z")
	applied := claimLabelEvent("labeled", sessionOwner, sessionLabeledAt)
	cases := map[string]struct {
		timeline []string
		since    time.Time
		want     string
	}{
		"a person removed it after the claim began": {
			timeline: []string{applied, claimLabelEvent("unlabeled", sessionOwner, "2026-12-22T05:00:00Z")},
			since:    removedAt.Add(-time.Hour), want: sessionOwner,
		},
		"the removal is not after the claim began": {
			timeline: []string{applied, claimLabelEvent("unlabeled", sessionOwner, "2026-12-22T05:00:00Z")},
			since:    removedAt,
		},
		"the hive removed it": {
			timeline: []string{applied, claimLabelEvent("unlabeled", sessionAppBot, "2026-12-22T05:00:00Z")},
			since:    removedAt.Add(-time.Hour),
		},
		"it was applied again afterwards": {
			timeline: []string{applied, claimLabelEvent("unlabeled", sessionOwner, "2026-12-22T05:00:00Z"), claimLabelEvent("labeled", sessionAppBot, "2026-12-22T05:01:00Z")},
			since:    removedAt.Add(-time.Hour),
		},
		"it is still on": {timeline: []string{applied}, since: removedAt.Add(-time.Hour)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := sessionClient(t, sessionClaimForge{timeline: tc.timeline})
			by, at, err := c.HumanClaimLabelRemovedBy(context.Background(), "o/r", 42, tc.since)
			if err != nil || by != tc.want {
				t.Fatalf("removed by = %q, %v; want %q", by, err, tc.want)
			}
			if tc.want != "" && !at.Equal(removedAt) {
				t.Fatalf("removed at %v, want %v", at, removedAt)
			}
		})
	}
}

// handLabelSweepClient is a client for the stage sweep's two reconcilers over
// o/r#42, with claims on and the App identity installed.
func handLabelSweepClient(t *testing.T, in sessionClaimForge, deletes *atomic.Int32) *Client {
	t.Helper()
	inner := sessionClaimServer(t, in)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/repos/o/r/issues/42/labels/") && r.Method == http.MethodDelete {
			deletes.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		inner.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv, "o", []string{"r"})
	enableClaims(c, time.Hour)
	c.SetMutationBoundary(replayTestBoundary(t))
	return c
}

func handLabelSweepInput(labels ...string) IssueStageInput {
	return IssueStageInput{Repo: "o/r", Number: 42, Labels: labels, UpdatedAt: claimUpdated}
}

// The stage sweep used to remove a hand-applied hive/claimed-by-human as a
// stale mirror of the ledger: on #25951 the owner's label came off ten
// minutes after they applied it, before any agent had asked the claim gate.
// It is now recorded as the person's claim and stays on.
func TestReconcileStaleHumanClaimLabel_HandAppliedLabelIsRecordedNotRemoved(t *testing.T) {
	resetStaleClaimLabelReports()
	var deletes atomic.Int32
	c := handLabelSweepClient(t, ownerClaimedByHand(), &deletes)
	c.SetIssueClaimLedger(func(string, int) (issueclaim.Claim, bool) { return issueclaim.Claim{}, false })
	var recorded []HumanClaim
	c.SetHumanClaimLabelHooks(func(repo string, number int, claim HumanClaim) bool {
		if repo != "o/r" || number != 42 {
			t.Errorf("recorded for %s#%d, want o/r#42", repo, number)
		}
		recorded = append(recorded, claim)
		return true
	}, nil)

	if c.reconcileStaleHumanClaimLabel(context.Background(), handLabelSweepInput(claimedByHumanLabel), time.Now(), nil) {
		t.Fatal("a hand-applied claim label was removed as stale")
	}
	if deletes.Load() != 0 {
		t.Fatalf("label deletes = %d, want 0", deletes.Load())
	}
	if len(recorded) != 1 {
		t.Fatalf("recorded %d claims, want 1", len(recorded))
	}
	if login, ok := claims.ParseHumanClaimReason(recorded[0].Reason); !ok || login != sessionOwner || !recorded[0].Label {
		t.Fatalf("recorded claim = %+v, want the labeler's label claim", recorded[0])
	}
}

// The recorder refuses a label whose claim has lapsed, and the hive's own
// label is never offered to it: both come off as stale, as before.
func TestReconcileStaleHumanClaimLabel_LapsedOrHiveAppliedLabelStillComesOff(t *testing.T) {
	botLabel := sessionClaimForge{
		labels:   []string{claimedByHumanLabel},
		timeline: []string{claimLabelEvent("labeled", sessionAppBot, sessionLabeledAt)},
	}
	cases := map[string]struct {
		forge       sessionClaimForge
		wantOffered bool
	}{
		"hand-applied but lapsed": {forge: ownerClaimedByHand(), wantOffered: true},
		"applied by the hive":     {forge: botLabel},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			resetStaleClaimLabelReports()
			var deletes atomic.Int32
			c := handLabelSweepClient(t, tc.forge, &deletes)
			c.SetIssueClaimLedger(func(string, int) (issueclaim.Claim, bool) { return issueclaim.Claim{}, false })
			offered := false
			c.SetHumanClaimLabelHooks(func(string, int, HumanClaim) bool { offered = true; return false }, nil)
			if !c.reconcileStaleHumanClaimLabel(context.Background(), handLabelSweepInput(claimedByHumanLabel), time.Now(), nil) {
				t.Fatal("the stale label was not removed")
			}
			if deletes.Load() != 1 {
				t.Fatalf("label deletes = %d, want 1", deletes.Load())
			}
			if offered != tc.wantOffered {
				t.Fatalf("recorder consulted = %v, want %v", offered, tc.wantOffered)
			}
		})
	}
}

// Not knowing who applied the label is not a reason to remove it.
func TestReconcileStaleHumanClaimLabel_TimelineFailureKeepsTheLabel(t *testing.T) {
	resetStaleClaimLabelReports()
	var deletes atomic.Int32
	in := ownerClaimedByHand()
	in.timelineStatus = http.StatusInternalServerError
	c := handLabelSweepClient(t, in, &deletes)
	c.SetIssueClaimLedger(func(string, int) (issueclaim.Claim, bool) { return issueclaim.Claim{}, false })
	c.SetHumanClaimLabelHooks(func(string, int, HumanClaim) bool {
		t.Error("recorder called although the timeline could not be read")
		return true
	}, nil)
	if c.reconcileStaleHumanClaimLabel(context.Background(), handLabelSweepInput(claimedByHumanLabel), time.Now(), nil) || deletes.Load() != 0 {
		t.Fatalf("label removed on a failed timeline read (deletes=%d)", deletes.Load())
	}
}

// Taking the label off by hand releases the person's claim it stood for, so
// the issue is offerable again without waiting out the human claim TTL.
func TestReconcileRemovedHumanClaimLabel_ReleasesThePersonsClaim(t *testing.T) {
	claimedAt, _ := time.Parse(time.RFC3339, sessionLabeledAt)
	removed := sessionClaimForge{timeline: []string{
		claimLabelEvent("labeled", sessionOwner, sessionLabeledAt),
		claimLabelEvent("unlabeled", sessionOwner, "2026-12-22T05:00:00Z"),
	}}
	humanClaim := func(string, int) (issueclaim.Claim, bool) {
		return issueclaim.Claim{Identity: sessionOwner, Kind: string(claims.KindHuman), StartedAt: claimedAt, ExpiresAt: time.Now().Add(time.Hour), Source: issueclaim.SourceLease}, true
	}
	type call struct {
		by string
		at time.Time
	}
	run := func(t *testing.T, forge sessionClaimForge, ledger func(string, int) (issueclaim.Claim, bool), labels []string, answer bool) (bool, []call) {
		t.Helper()
		var deletes atomic.Int32
		c := handLabelSweepClient(t, forge, &deletes)
		c.SetIssueClaimLedger(ledger)
		var calls []call
		c.SetHumanClaimLabelHooks(nil, func(repo string, number int, by string, at time.Time) bool {
			if repo != "o/r" || number != 42 {
				t.Errorf("release for %s#%d, want o/r#42", repo, number)
			}
			calls = append(calls, call{by, at})
			return answer
		})
		return c.reconcileRemovedHumanClaimLabel(context.Background(), handLabelSweepInput(labels...), time.Now(), nil), calls
	}

	released, calls := run(t, removed, humanClaim, nil, true)
	if !released || len(calls) != 1 || calls[0].by != sessionOwner {
		t.Fatalf("released = %v, calls = %+v; want one release by %s", released, calls, sessionOwner)
	}
	if want, _ := time.Parse(time.RFC3339, "2026-12-22T05:00:00Z"); !calls[0].at.Equal(want) {
		t.Fatalf("release dated %v, want the removal's time %v", calls[0].at, want)
	}

	// The ledger refusing the release (not the holder, not an owner) is not
	// a release.
	if released, calls := run(t, removed, humanClaim, nil, false); released || len(calls) != 1 {
		t.Fatalf("refused release = %v, calls = %+v; want asked once and not released", released, calls)
	}
	// The label is still on: nothing to release, and the timeline is not read.
	failing := removed
	failing.timelineStatus = http.StatusInternalServerError
	if released, calls := run(t, failing, humanClaim, []string{claimedByHumanLabel}, true); released || len(calls) != 0 {
		t.Fatalf("label still on: released = %v, calls = %+v; want nothing", released, calls)
	}
	// A failed timeline read keeps the claim.
	if released, calls := run(t, failing, humanClaim, nil, true); released || len(calls) != 0 {
		t.Fatalf("failed read: released = %v, calls = %+v; want nothing", released, calls)
	}
	// An agent session's claim is not a person's: its missing label releases
	// nothing.
	contributorClaim := func(string, int) (issueclaim.Claim, bool) {
		return issueclaim.Claim{Identity: sessionOwner, Kind: string(claims.KindContributor), StartedAt: claimedAt, ExpiresAt: time.Now().Add(time.Hour)}, true
	}
	if released, calls := run(t, removed, contributorClaim, nil, true); released || len(calls) != 0 {
		t.Fatalf("contributor claim: released = %v, calls = %+v; want nothing", released, calls)
	}
	// No live claim at all.
	none := func(string, int) (issueclaim.Claim, bool) { return issueclaim.Claim{}, false }
	if released, calls := run(t, removed, none, nil, true); released || len(calls) != 0 {
		t.Fatalf("no claim: released = %v, calls = %+v; want nothing", released, calls)
	}
	// The hive took the label off (a release hook, the stale-label sweep).
	byHive := sessionClaimForge{timeline: []string{
		claimLabelEvent("labeled", sessionOwner, sessionLabeledAt),
		claimLabelEvent("unlabeled", sessionAppBot, "2026-12-22T05:00:00Z"),
	}}
	if released, calls := run(t, byHive, humanClaim, nil, true); released || len(calls) != 0 {
		t.Fatalf("removed by the hive: released = %v, calls = %+v; want nothing", released, calls)
	}
}

// With no release hook installed the reconciler is inert.
func TestReconcileRemovedHumanClaimLabel_NoHookIsInert(t *testing.T) {
	var deletes atomic.Int32
	in := sessionClaimForge{timelineStatus: http.StatusInternalServerError}
	c := handLabelSweepClient(t, in, &deletes)
	c.SetIssueClaimLedger(func(string, int) (issueclaim.Claim, bool) {
		return issueclaim.Claim{Identity: sessionOwner, Kind: string(claims.KindHuman), ExpiresAt: time.Now().Add(time.Hour)}, true
	})
	if c.reconcileRemovedHumanClaimLabel(context.Background(), handLabelSweepInput(), time.Now(), nil) {
		t.Fatal("released with no hook installed")
	}
	var nilClient *Client
	nilClient.SetHumanClaimLabelHooks(nil, nil)
	if nilClient.reconcileRemovedHumanClaimLabel(context.Background(), handLabelSweepInput(), time.Now(), nil) {
		t.Fatal("nil client released a claim")
	}
}

// A ledger keyed by the bare repository name is found too.
func TestReconcileRemovedHumanClaimLabel_BareRepoLedgerKey(t *testing.T) {
	claimedAt, _ := time.Parse(time.RFC3339, sessionLabeledAt)
	var deletes atomic.Int32
	c := handLabelSweepClient(t, sessionClaimForge{timeline: []string{
		claimLabelEvent("labeled", sessionOwner, sessionLabeledAt),
		claimLabelEvent("unlabeled", sessionOwner, "2026-12-22T05:00:00Z"),
	}}, &deletes)
	c.SetIssueClaimLedger(func(repo string, _ int) (issueclaim.Claim, bool) {
		if repo != "r" {
			return issueclaim.Claim{}, false
		}
		return issueclaim.Claim{Identity: sessionOwner, Kind: string(claims.KindHuman), StartedAt: claimedAt, ExpiresAt: time.Now().Add(time.Hour)}, true
	})
	released := false
	c.SetHumanClaimLabelHooks(nil, func(string, int, string, time.Time) bool { released = true; return true })
	if !c.reconcileRemovedHumanClaimLabel(context.Background(), handLabelSweepInput(), time.Now(), nil) || !released {
		t.Fatal("a claim keyed by the bare repo name was not released")
	}
}

// The webhook delivery says whether an agent opened the PR: the gh-wrapper
// identity footer marks it, a hand-written body does not. Either way the PR
// still covers the issue it closes; the marker only decides whose PR it is.
func TestWebhookPRClaimDelivery_HiveMarked(t *testing.T) {
	c, _ := setupWebhookCacheTest(t)
	c.SetAppBotLogin("hive[bot]")
	var got []PRClaimDelivery
	SetPRClaimsHook(func(d PRClaimDelivery) { got = append(got, d) })
	t.Cleanup(func() { SetPRClaimsHook(nil) })

	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{"hand-written body", "Fixes #7\n\nDone by hand.", false},
		{"gh-wrapper agent footer", "Fixes #7\n\n---\n🐝 **Hive Agent**: `unknown` | **SHA:** `63827efcec`\n", true},
	} {
		got = nil
		if _, err := c.HandleWebhookEvent("pull_request", webhookPRPayload("opened", webhookPRObject(9, tc.body, "andy", "open"))); err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 {
			t.Fatalf("%s: hook calls = %d, want 1", tc.name, len(got))
		}
		if got[0].HiveMarked != tc.want {
			t.Fatalf("%s: HiveMarked = %v, want %v", tc.name, got[0].HiveMarked, tc.want)
		}
		if n := len(got[0].CoveringClaims()); n != 1 {
			t.Fatalf("%s: covering claims = %d, want 1", tc.name, n)
		}
	}
}
