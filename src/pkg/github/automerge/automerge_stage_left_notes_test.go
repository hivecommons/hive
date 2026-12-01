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

// leftNotesHarness drives PR 9 through the stage engine the way a person's
// PR moves: a trusted head conflicting at 071, then a new head the reviewer
// asks a requires_human question about at 085, which a trusted merger's
// approval takes to 090.
type leftNotesHarness struct {
	t       *testing.T
	api     *stageAPI
	clock   *contributorLaneClock
	e       *Engine
	store   *stagelabels.Store
	verdict ContributorLaneVerdict
	reviews []map[string]any
}

const held071 = "is held at `" + "stage/071-needs-author" + "`"

func newLeftNotesHarness(t *testing.T, quiet bool) (*leftNotesHarness, func()) {
	t.Helper()
	api, closeAPI := seededStageAPI(t)
	api.statefulComments = true
	h := &leftNotesHarness{t: t, api: api}
	api.extra = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widget/pulls/9/reviews" {
			return false
		}
		out := h.reviews
		if out == nil {
			out = []map[string]any{}
		}
		_ = json.NewEncoder(w).Encode(out)
		return true
	}
	h.clock = &contributorLaneClock{at: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
	h.verdict = ContributorLaneVerdict{Configured: true, Verdict: "requires_human", DecisionFinding: "the security review asks an owner about the token cache"}
	h.e, h.store = humanStageEngine(t, api.url, h.clock, &h.verdict, 0)
	h.e.stageLabelPolicy = func() StageLabelPolicy {
		return StageLabelPolicy{Enabled: true, StalledRequireQuiet: true, QuietNotifications: quiet}
	}
	h.e.SetMergerAuthorizer(func(login string) bool { return strings.EqualFold(strings.TrimSpace(login), "maint1") })
	return h, closeAPI
}

func (h *leftNotesHarness) record() stagelabels.Record {
	h.t.Helper()
	rec, ok := h.store.Get(stageKey("acme", "widget", 9))
	if !ok {
		h.t.Fatal("pr 9 not tracked")
	}
	return rec
}

func (h *leftNotesHarness) bodies() []string {
	var out []string
	for _, c := range h.api.posted[9] {
		b, _ := c["body"].(string)
		out = append(out, b)
	}
	return out
}

func (h *leftNotesHarness) withPrefix(prefix string) string {
	h.t.Helper()
	for _, b := range h.bodies() {
		if strings.HasPrefix(b, prefix) {
			return b
		}
	}
	h.t.Fatalf("no comment starting %q: %q", prefix, h.bodies())
	return ""
}

func (h *leftNotesHarness) statusCard() string {
	h.t.Helper()
	for _, b := range h.bodies() {
		if prstatus.IsStatusComment(b) {
			return b
		}
	}
	h.t.Fatalf("no status comment: %q", h.bodies())
	return ""
}

// decisionEdits counts the edits that rewrote an 085 entry comment.
func (h *leftNotesHarness) decisionEdits(superseded bool) int {
	n := 0
	for _, b := range h.api.commentEdits {
		if strings.HasPrefix(b, stagelabels.DecisionCommentMarker) && strings.Contains(b, stagelabels.DecisionSupersededMarker) == superseded {
			n++
		}
	}
	return n
}

func (h *leftNotesHarness) sweep(pr *gh.PullRequest, reason string, role stagelabels.Role, withVerdict bool) {
	h.t.Helper()
	pr.User = &gh.User{Login: gh.Ptr("clubanderson")}
	h.e.recordStage(stageLaneContributor, "acme/widget", "acme", "widget", pr, reason, false, nil)
	if withVerdict {
		h.e.noteStageVerdict("acme", "widget", 9, h.verdict)
	}
	h.e.noteStageRole("acme", "widget", 9, role)
	if _, err := h.e.ApplyStageLabels(context.Background()); err != nil {
		h.t.Fatal(err)
	}
}

// at071 holds a trusted person's conflicting head "aaa" at 071.
func (h *leftNotesHarness) at071() {
	h.t.Helper()
	h.at071On("aaa")
}

func (h *leftNotesHarness) at071On(head string) {
	h.t.Helper()
	h.sweep(trustedHuman071PR(9, head, "author/human"), "conflicting", stagelabels.RoleTrusted, false)
	if rec := h.record(); rec.Stage != stagelabels.NeedsAuthor {
		h.t.Fatalf("071 phase: stage=%v reason=%q, want 071", rec.Stage, rec.Reason)
	}
}

// at085 parks head on the reviewer's requires_human question, with no
// trusted approval on it (past the cache of any earlier read). An approval
// is bound to its head, so a return to 085 from 090 takes a new one.
func (h *leftNotesHarness) at085(label, head string) {
	h.t.Helper()
	h.clock.at = h.clock.at.Add(humanChecksTTL + time.Minute)
	h.reviews = nil
	pr := stagePR(9, "role/untrusted", "author/human", label)
	pr.Head.SHA = gh.Ptr(head)
	h.sweep(pr, contributorLaneReasonAuthorAssociation, stagelabels.RoleUntrusted, true)
	if rec := h.record(); rec.Stage != stagelabels.NeedsDecision {
		h.t.Fatalf("085 phase: stage=%v reason=%q, want 085", rec.Stage, rec.Reason)
	}
}

// at090 has a trusted merger approve the head, past the cache of the 085
// read.
func (h *leftNotesHarness) at090(label string) {
	h.t.Helper()
	h.clock.at = h.clock.at.Add(humanChecksTTL + time.Minute)
	h.reviews = []map[string]any{{"id": 1, "state": "APPROVED", "commit_id": "sha", "user": map[string]any{"login": "maint1"}}}
	h.sweep(stagePR(9, "role/untrusted", "author/human", label), contributorLaneReasonAuthorAssociation, stagelabels.RoleUntrusted, true)
	if rec := h.record(); rec.Stage != stagelabels.ReadyForHumanMerge || rec.Reason != approvedRequiresHumanReason {
		h.t.Fatalf("090 phase: stage=%v reason=%q, want 090 %q", rec.Stage, rec.Reason, approvedRequiresHumanReason)
	}
}

func asksForDecision(body string) bool {
	return strings.Contains(body, "Needs a decision") || strings.Contains(body, "Needs a manual merge decision")
}

// A person's PR that goes 071 → 085 → 090 must not keep notes saying it is
// still at 071 or still waiting on a decision (projectbluefin/server#653): at
// 090 the status card had lost neither its human-071-note section ("this PR
// is held at `stage/071-needs-author`") nor had the 085 comment stopped
// saying "Needs a decision, not a merge", next to a correct "Ready for a
// human merge" line. Quiet notifications, the default. Back at 085 the
// comment asks again, once.
func TestLeavingStagesRetiresTheirNotesAtReady(t *testing.T) {
	h, done := newLeftNotesHarness(t, true)
	defer done()

	// 071: the note is the status card's human-071-note section.
	h.at071()
	if note, ok := prstatus.Get(h.statusCard(), prstatus.KeyHuman071Note); !ok || !strings.Contains(note, held071) {
		t.Fatalf("071 phase: no human-071-note section on the card:\n%s", h.statusCard())
	}

	// 085: leaving 071 retires its note once.
	h.at085(stagelabels.NeedsAuthor.Label(), "sha")
	if body := h.withPrefix(stagelabels.DecisionCommentMarker); !asksForDecision(body) {
		t.Fatalf("085 phase: entry comment does not ask for the decision:\n%s", body)
	}
	if !h.record().Human071NoteRetired {
		t.Fatalf("085 phase: the 071 note is not recorded as retired: %+v", h.record())
	}

	// A second hive 085 comment from before the upsert (two marker
	// comments on one PR): each must stop asking.
	h.api.issueComments = map[int][]map[string]any{9: {{"id": int64(777), "body": stagelabels.DecisionCommentMarker + "\nNeeds a decision, not a merge (older copy).", "user": map[string]any{"login": testHiveAppBotLogin}}}}

	// 090: a trusted merger approves the head.
	h.at090(stagelabels.NeedsDecision.Label())
	card := h.statusCard()
	if _, ok := prstatus.Get(card, prstatus.KeyStageReady); !ok {
		t.Fatalf("090 phase: no stage-ready line on the card:\n%s", card)
	}
	if note, ok := prstatus.Get(card, prstatus.KeyHuman071Note); ok {
		t.Fatalf("the PR left 071 but the card still carries its note:\n%s", note)
	}
	for _, b := range h.bodies() {
		if strings.Contains(b, held071) {
			t.Fatalf("a hive comment still says the PR is held at 071:\n%s", b)
		}
		if asksForDecision(b) {
			t.Fatalf("a hive comment still asks for a decision at 090:\n%s", b)
		}
	}
	// The 085 comment is edited, not deleted: it says what superseded it.
	body := h.withPrefix(stagelabels.DecisionCommentMarker)
	if !strings.Contains(body, "`"+stagelabels.ReadyForHumanMerge.Label()+"`") || !strings.Contains(body, "no longer pending") {
		t.Fatalf("085 comment was not marked superseded by 090:\n%s", body)
	}
	if n := h.decisionEdits(true); n != 2 {
		t.Fatalf("085 comments marked superseded = %d, want both (edits %q)", n, h.api.commentEdits)
	}
	if !h.record().DecisionCommentRetired {
		t.Fatalf("090 phase: the 085 comment is not recorded as retired: %+v", h.record())
	}
	h.api.issueComments = nil

	// Back to 085 (a new head the approval does not cover): the
	// superseded comment is rewritten with the question, and a further
	// pass leaves it alone.
	h.at085(stagelabels.ReadyForHumanMerge.Label(), "sha2")
	body = h.withPrefix(stagelabels.DecisionCommentMarker)
	if !asksForDecision(body) || strings.Contains(body, stagelabels.DecisionSupersededMarker) {
		t.Fatalf("back at 085 the comment still reads superseded:\n%s", body)
	}
	asked := h.decisionEdits(false)
	h.at085(stagelabels.NeedsDecision.Label(), "sha2")
	if n := h.decisionEdits(false); n != asked {
		t.Fatalf("a steady 085 rewrote its comment again: %d edits, want %d", n, asked)
	}

	// A return on the same head and cause (an approval taken back) is
	// otherwise a quiet pass: the retired mark alone brings the question
	// back, once.
	h.store.MarkDecisionCommentRetired(stageKey("acme", "widget", 9), true)
	h.at085(stagelabels.NeedsDecision.Label(), "sha2")
	if n := h.decisionEdits(false); n != asked+1 {
		t.Fatalf("a retired 085 comment on the same head was not rewritten: %d edits, want %d", n, asked+1)
	}
	if h.record().DecisionCommentRetired {
		t.Fatalf("the rewritten 085 comment is still marked retired: %+v", h.record())
	}
}

// With notifications in normal mode the 071 note is a comment of its own;
// leaving 071 rewrites it as superseded, naming where the PR is now.
func TestLeavingNeedsAuthorSupersedesTheNoteComment(t *testing.T) {
	h, done := newLeftNotesHarness(t, false)
	defer done()

	h.at071()
	if note := h.withPrefix(TrustedHuman071MarkerPrefix); !strings.Contains(note, held071) {
		t.Fatalf("071 phase: the note does not say the PR is held:\n%s", note)
	}

	h.at085(stagelabels.NeedsAuthor.Label(), "sha")
	note := h.withPrefix(TrustedHuman071MarkerPrefix)
	for _, want := range []string{human071SupersededMarker, "no longer at `" + stagelabels.NeedsAuthor.Label() + "`", "now at `" + stagelabels.NeedsDecision.Label() + "`"} {
		if !strings.Contains(note, want) {
			t.Fatalf("071 note not superseded (missing %q):\n%s", want, note)
		}
	}
	if strings.Contains(note, held071) {
		t.Fatalf("the superseded 071 note still says the PR is held:\n%s", note)
	}
	if !h.record().Human071NoteRetired {
		t.Fatalf("the 071 note is not recorded as retired: %+v", h.record())
	}
}

// The 071 note a PR gets again when it returns to 071 on the head it left
// with (hivecommons/hive#20866) is not a fresh ping: in normal mode it
// @-mentions the author only for a new head, or for a cause it has not
// mentioned them for. Quiet mode already gated the mention on the cause.
func TestReturnTo071OnSameHeadDoesNotMentionAgain(t *testing.T) {
	const mention = "@clubanderson"
	for _, quiet := range []bool{false, true} {
		name := "normal"
		if quiet {
			name = "quiet"
		}
		t.Run(name, func(t *testing.T) {
			h, done := newLeftNotesHarness(t, quiet)
			defer done()
			// The current 071 note: the newest standalone comment, or the
			// status card's section.
			note := func() string {
				t.Helper()
				if quiet {
					body, ok := prstatus.Get(h.statusCard(), prstatus.KeyHuman071Note)
					if !ok {
						t.Fatalf("no human-071-note section on the card:\n%s", h.statusCard())
					}
					return body
				}
				last := ""
				for _, b := range h.bodies() {
					if strings.HasPrefix(b, TrustedHuman071MarkerPrefix) && !strings.Contains(b, human071SupersededMarker) {
						last = b
					}
				}
				if last == "" {
					t.Fatalf("no current 071 note: %q", h.bodies())
				}
				return last
			}

			h.at071()
			if body := note(); !strings.Contains(body, mention) {
				t.Fatalf("the first 071 note does not mention the author:\n%s", body)
			}

			// 050 and back to 071 on the same head, for the same cause: the
			// lane has no verdict on "aaa" (humanStageEngine answers only
			// for "sha…" heads), so the head waits on its review.
			h.clock.at = h.clock.at.Add(humanChecksTTL + time.Minute)
			pr := stagePR(9, "role/untrusted", "author/human", stagelabels.NeedsAuthor.Label())
			pr.Head.SHA = gh.Ptr("aaa")
			h.sweep(pr, contributorLaneReasonAuthorAssociation, stagelabels.RoleUntrusted, true)
			if rec := h.record(); rec.Stage != stagelabels.ReviewPending || !rec.Human071NoteRetired || rec.NudgeHead != "aaa" {
				t.Fatalf("050 phase: stage=%v reason=%q retired=%v nudge head=%q, want 050, retired, aaa", rec.Stage, rec.Reason, rec.Human071NoteRetired, rec.NudgeHead)
			}
			h.at071()
			body := note()
			if !strings.Contains(body, held071) {
				t.Fatalf("the note was not posted again on the return to 071:\n%s", body)
			}
			if strings.Contains(body, mention) {
				t.Fatalf("the return to 071 on the same head pinged the author again:\n%s", body)
			}

			// A new head is a new ask in normal mode; quiet mode mentions
			// only for a new cause.
			h.clock.at = h.clock.at.Add(time.Minute)
			h.at071On("bbb")
			if body := note(); strings.Contains(body, mention) == quiet {
				t.Fatalf("new head: mention=%v, want %v:\n%s", strings.Contains(body, mention), !quiet, body)
			}
		})
	}
}
