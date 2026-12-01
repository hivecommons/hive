package automerge

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/prstatus"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A person's PR that goes 071 → 085 → 090 must not keep notes saying it is
// still at 071 or still waiting on a decision (projectbluefin/server#653): at
// 090 the status card had lost neither its human-071-note section ("this PR
// is held at `stage/071-needs-author`") nor had the 085 comment stopped
// saying "Needs a decision, not a merge", next to a correct "Ready for a
// human merge" line. Quiet notifications, the default.
func TestLeavingStagesRetiresTheirNotesAtReady(t *testing.T) {
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	api.statefulComments = true
	var reviews []map[string]any
	api.extra = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widget/pulls/9/reviews" {
			return false
		}
		out := reviews
		if out == nil {
			out = []map[string]any{}
		}
		_ = json.NewEncoder(w).Encode(out)
		return true
	}
	clock := &contributorLaneClock{at: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
	verdict := ContributorLaneVerdict{Configured: true, Verdict: "requires_human", DecisionFinding: "the security review asks an owner about the token cache"}
	e, store := humanStageEngine(t, api.url, clock, &verdict, 0)
	e.stageLabelPolicy = func() StageLabelPolicy {
		return StageLabelPolicy{Enabled: true, StalledRequireQuiet: true, QuietNotifications: true}
	}
	e.SetMergerAuthorizer(func(login string) bool { return strings.EqualFold(strings.TrimSpace(login), "maint1") })
	ctx := context.Background()
	key := stageKey("acme", "widget", 9)
	stage := func() stagelabels.Record {
		t.Helper()
		rec, ok := store.Get(key)
		if !ok {
			t.Fatal("pr 9 not tracked")
		}
		return rec
	}
	bodies := func() []string {
		var out []string
		for _, c := range api.posted[9] {
			b, _ := c["body"].(string)
			out = append(out, b)
		}
		return out
	}
	statusCard := func() string {
		t.Helper()
		for _, b := range bodies() {
			if prstatus.IsStatusComment(b) {
				return b
			}
		}
		t.Fatalf("no status comment: %q", bodies())
		return ""
	}
	decisionComment := func() string {
		t.Helper()
		for _, b := range bodies() {
			if strings.HasPrefix(b, stagelabels.DecisionCommentMarker) {
				return b
			}
		}
		t.Fatalf("no 085 entry comment: %q", bodies())
		return ""
	}
	sweep := func(pr *gh.PullRequest, reason string, role stagelabels.Role, withVerdict bool) {
		t.Helper()
		pr.User = &gh.User{Login: gh.Ptr("clubanderson")}
		e.recordStage(stageLaneContributor, "acme/widget", "acme", "widget", pr, reason, false, nil)
		if withVerdict {
			e.noteStageVerdict("acme", "widget", 9, verdict)
		}
		e.noteStageRole("acme", "widget", 9, role)
		if _, err := e.ApplyStageLabels(ctx); err != nil {
			t.Fatal(err)
		}
	}
	const held071 = "is held at `" + "stage/071-needs-author" + "`"

	// 071: a trusted person's head conflicts with the base; the note is the
	// status card's human-071-note section.
	pr071 := trustedHuman071PR(9, "aaa", "author/human")
	sweep(pr071, "conflicting", stagelabels.RoleTrusted, false)
	if rec := stage(); rec.Stage != stagelabels.NeedsAuthor {
		t.Fatalf("071 phase: stage=%v reason=%q, want 071", rec.Stage, rec.Reason)
	}
	if note, ok := prstatus.Get(statusCard(), prstatus.KeyHuman071Note); !ok || !strings.Contains(note, held071) {
		t.Fatalf("071 phase: no human-071-note section on the card:\n%s", statusCard())
	}

	// 085: a new head whose verdict is requires_human, no approval yet.
	clock.at = clock.at.Add(10 * time.Minute)
	sweep(stagePR(9, "role/untrusted", "author/human", stagelabels.NeedsAuthor.Label()), contributorLaneReasonAuthorAssociation, stagelabels.RoleUntrusted, true)
	if rec := stage(); rec.Stage != stagelabels.NeedsDecision {
		t.Fatalf("085 phase: stage=%v reason=%q, want 085", rec.Stage, rec.Reason)
	}
	if body := decisionComment(); !strings.Contains(body, "Needs a decision") && !strings.Contains(body, "Needs a manual merge decision") {
		t.Fatalf("085 phase: entry comment does not ask for the decision:\n%s", body)
	}

	// 090: a trusted merger approves the head, past the negative cache of
	// the 085 read.
	clock.at = clock.at.Add(humanChecksTTL + time.Minute)
	reviews = []map[string]any{{"id": 1, "state": "APPROVED", "commit_id": "sha", "user": map[string]any{"login": "maint1"}}}
	sweep(stagePR(9, "role/untrusted", "author/human", stagelabels.NeedsDecision.Label()), contributorLaneReasonAuthorAssociation, stagelabels.RoleUntrusted, true)
	if rec := stage(); rec.Stage != stagelabels.ReadyForHumanMerge || rec.Reason != approvedRequiresHumanReason {
		t.Fatalf("090 phase: stage=%v reason=%q, want 090 %q", rec.Stage, rec.Reason, approvedRequiresHumanReason)
	}

	card := statusCard()
	if _, ok := prstatus.Get(card, prstatus.KeyStageReady); !ok {
		t.Fatalf("090 phase: no stage-ready line on the card:\n%s", card)
	}
	if note, ok := prstatus.Get(card, prstatus.KeyHuman071Note); ok {
		t.Fatalf("the PR left 071 but the card still carries its note:\n%s", note)
	}
	for _, b := range bodies() {
		if strings.Contains(b, held071) {
			t.Fatalf("a hive comment still says the PR is held at 071:\n%s", b)
		}
		if strings.Contains(b, "Needs a decision") || strings.Contains(b, "Needs a manual merge decision") {
			t.Fatalf("a hive comment still asks for a decision at 090:\n%s", b)
		}
	}
	// The 085 comment is edited, not deleted: it says what superseded it.
	body := decisionComment()
	if !strings.Contains(body, "`"+stagelabels.ReadyForHumanMerge.Label()+"`") || !strings.Contains(body, "no longer pending") {
		t.Fatalf("085 comment was not marked superseded by 090:\n%s", body)
	}
}
