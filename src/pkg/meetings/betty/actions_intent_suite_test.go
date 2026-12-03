package betty

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/meetings/actions"
)

// Action-request routing: every way a meeting asks Betty to draft an item,
// and the lookalikes that must stay ordinary conversation.

func TestIntentActionRequests(t *testing.T) {
	cases := []struct {
		rest    string
		typ     actions.Type
		subject string
		ok      bool
	}{
		// Issues and bugs.
		{"open an issue for the lobby timeout", actions.TypeIssue, "the lobby timeout", true},
		{"file a bug about login loops", actions.TypeIssue, "login loops", true},
		{"can you create a ticket on flaky ci", actions.TypeIssue, "flaky ci", true},
		{"raise a ticket for the deploy blocker", actions.TypeIssue, "the deploy blocker", true},
		{"log a bug for the retry storm", actions.TypeIssue, "the retry storm", true},
		{"submit a ticket about the cert rotation", actions.TypeIssue, "the cert rotation", true},
		{"turn that into an issue", actions.TypeIssue, "", true},
		{"open a bug for the audio dropouts", actions.TypeIssue, "the audio dropouts", true},
		// RFCs.
		{"make that an rfc", actions.TypeRFC, "", true},
		{"turn this into an rfc", actions.TypeRFC, "", true},
		{"write an rfc for calendar sync", actions.TypeRFC, "calendar sync", true},
		{"draft an rfc about the api versioning", actions.TypeRFC, "the api versioning", true},
		{"create an rfc covering the rollout plan", actions.TypeRFC, "the rollout plan", true},
		// Spek sessions and designs.
		{"start a spek session on calendar sync", actions.TypeSpek, "calendar sync", true},
		{"kick off a speck about onboarding", actions.TypeSpek, "onboarding", true},
		{"let's start a spektacular session for the inbox", actions.TypeSpek, "the inbox", true},
		{"open an inception session on rate limits", actions.TypeSpek, "rate limits", true},
		{"start a spec session for the inbox", actions.TypeSpek, "the inbox", true},
		{"write up a quick spec", actions.TypeSpek, "", true},
		{"can you write a spec for the login flow", actions.TypeSpek, "the login flow", true},
		{"open a spec on rate limits", actions.TypeSpek, "rate limits", true},
		{"start designs for the dashboard", actions.TypeSpek, "the dashboard", true},
		{"draft a design for the inbox", actions.TypeSpek, "the inbox", true},
		{"create a design doc for calendar sync", actions.TypeSpek, "calendar sync", true},
		{"design a feature for search", actions.TypeSpek, "search", true},
		{"build a feature that exports notes", actions.TypeSpek, "exports notes", true},
		{"design the issue tracker", actions.TypeSpek, "issue tracker", true},
		{"build something to export notes", actions.TypeSpek, "export notes", true},
		{"design a spec for the layout", actions.TypeSpek, "the layout", true},
		// Knowledge notes and facts.
		{"save that as a knowledge note", actions.TypeKnowledge, "", true},
		{"add a knowledge item for the cert rotation", actions.TypeKnowledge, "the cert rotation", true},
		{"make a note that releases ship friday", actions.TypeKnowledge, "releases ship friday", true},
		{"save this to the knowledge base", actions.TypeKnowledge, "", true},
		{"store this as a fact for the demo", actions.TypeKnowledge, "the demo", true},
		{"jot down a note about the audio", actions.TypeKnowledge, "the audio", true},
		{"capture a knowledge note on the deploy freeze", actions.TypeKnowledge, "the deploy freeze", true},
		{"take a note that the build is green", actions.TypeKnowledge, "the build is green", true},
		{"put a note in the backlog", actions.TypeKnowledge, "in the backlog", true},
		{"record a knowledge note about the rollback", actions.TypeKnowledge, "the rollback", true},
		// Questions and talk about items are not requests.
		{"what is the issue with the lobby", "", "", false},
		{"how do i open an issue", "", "", false},
		{"when should we open an rfc", "", "", false},
		{"who opened that issue", "", "", false},
		{"is there an rfc for this", "", "", false},
		{"has anyone filed an issue", "", "", false},
		{"does the spec cover retries", "", "", false},
		{"the issue is the timeout", "", "", false},
		{"the spec says we retry twice", "", "", false},
		{"per the design we cache it", "", "", false},
		{"what does the design say", "", "", false},
		{"i filed an issue yesterday", "", "", false},
		{"check the issue tracker", "", "", false},
		{"please note that the deploy slipped", "", "", false},
		{"an rfc would help here", "", "", false},
		{"any issues with the audio", "", "", false},
		// Negations cancel a request.
		{"don't open an issue for that", "", "", false},
		{"never file a bug about it", "", "", false},
		{"do not create an rfc", "", "", false},
		{"without opening a ticket", "", "", false},
		// Design and build are requests only when they ask for something
		// to be made.
		{"design review at three", "", "", false},
		{"the design review happened yesterday", "", "", false},
		{"the build is green", "", "", false},
		{"make the build faster", "", "", false},
		{"open the build logs", "", "", false},
		{"build the docs site", "", "", false},
		{"we should design the onboarding flow", "", "", false},
		{"we should build a feature for search", "", "", false},
		{"i need to inspect the logs", "", "", false},
		{"that is a special case", "", "", false},
		{"", "", "", false},
		{"thanks", "", "", false},
	}
	for _, c := range cases {
		t.Run(c.rest, func(t *testing.T) {
			typ, subject, ok := DetectAction(c.rest)
			if typ != c.typ || subject != c.subject || ok != c.ok {
				t.Fatalf("DetectAction(%q) = (%q, %q, %v), want (%q, %q, %v)",
					c.rest, typ, subject, ok, c.typ, c.subject, c.ok)
			}
		})
	}
}

// A typed action request drafts an item and says it is waiting for
// approval; the draft carries the request and who made it.
func TestIntentActionDraftQueued(t *testing.T) {
	r := newActionRig(t, nil, nil)
	r.e.Observe(Line{Who: "Ana", Text: "Betty, open an issue for the lobby timeout"})
	rep := r.reply()
	if rep.Trigger != TriggerAction || !strings.Contains(rep.Text, "waiting for approval") || !strings.Contains(rep.Text, "The lobby timeout") {
		t.Fatalf("confirmation %+v", rep)
	}
	d := r.only()
	if d.Type != actions.TypeIssue || d.Title != "The lobby timeout" || d.RequestedBy != "Ana" ||
		!strings.Contains(d.Request, "lobby timeout") {
		t.Fatalf("draft %+v", d)
	}
	if r.created() != 0 {
		t.Fatal("she never creates the item herself")
	}
}

// A spoken action request is confirmed in chat: the draft takes the line
// before the ack/answer path, and nothing about it needs saying aloud.
func TestIntentSpokenActionRequest(t *testing.T) {
	r := newActionRig(t, answerLLM(), nil)
	r.e.Observe(Line{Who: "Ana", Text: "Betty, open an issue for the lobby timeout", Spoken: true})
	rep := r.reply()
	if rep.Trigger != TriggerAction || rep.Kind != KindChat {
		t.Fatalf("a draft confirmation is chat: %+v", rep)
	}
	if r.only().Type != actions.TypeIssue {
		t.Fatal("draft type")
	}
	r.none(testWait)
}

// "Make that an issue" with nothing to point at gets one clarifying
// question; the asker's next line becomes the subject, and "never mind"
// cancels.
func TestIntentActionClarifyAndCancel(t *testing.T) {
	r := newActionRig(t, nil, nil)
	r.e.Observe(Line{Who: "Ana", Text: "Betty, make that an issue"})
	rep := r.reply()
	if rep.Trigger != TriggerActionClarify || !strings.Contains(rep.Text, "What should it be about?") {
		t.Fatalf("clarify %+v", rep)
	}
	r.e.Observe(Line{Who: "Ana", Text: "the lobby timeout on join"})
	rep = r.reply()
	if rep.Trigger != TriggerAction || !strings.Contains(rep.Text, "The lobby timeout on join") {
		t.Fatalf("answer to the clarify %+v", rep)
	}
	d := r.only()
	if d.Type != actions.TypeIssue || d.Title != "The lobby timeout on join" {
		t.Fatalf("draft %+v", d)
	}

	c := newActionRig(t, nil, nil)
	c.e.Observe(Line{Who: "Bo", Text: "Betty, make that an rfc"})
	if rep := c.reply(); rep.Trigger != TriggerActionClarify {
		t.Fatalf("clarify %+v", rep)
	}
	c.e.Observe(Line{Who: "Bo", Text: "never mind"})
	if rep := c.reply(); rep.Trigger != TriggerActionClarify || rep.Text != actionCancelled {
		t.Fatalf("cancel %+v", rep)
	}
	if len(c.svc.List()) != 0 {
		t.Fatal("a cancelled clarify queues nothing")
	}
}

// A type turned off is said plainly, and no draft is queued.
func TestIntentActionTypeOff(t *testing.T) {
	r := newActionRig(t, nil, func(st *actions.Settings) { st.Types = []actions.Type{actions.TypeIssue} })
	r.e.Observe(Line{Who: "Ana", Text: "Betty, make that an rfc for the rollout"})
	rep := r.reply()
	if rep.Trigger != TriggerAction || !strings.Contains(rep.Text, "turned off") || !strings.Contains(rep.Text, "RFC") {
		t.Fatalf("type off %+v", rep)
	}
	if len(r.svc.List()) != 0 {
		t.Fatal("no draft when the type is off")
	}
}

// Actions turned off leave the line as an ordinary addressed request.
func TestIntentActionsDisabledFallsThrough(t *testing.T) {
	r := newActionRig(t, nil, func(st *actions.Settings) { st.Enabled = false })
	r.e.Observe(Line{Who: "Ana", Text: "Betty, open an issue for the lobby timeout"})
	rep := r.reply()
	if rep.Trigger != TriggerAddressed || rep.Text != fallbackNoModel {
		t.Fatalf("actions off: %+v", rep)
	}
	if len(r.svc.List()) != 0 {
		t.Fatal("no draft when actions are off")
	}
}

// An addressed question that is not an action stays conversation even with
// actions wired: no draft, no clarify.
func TestIntentNonActionQuestionStaysConversation(t *testing.T) {
	r := newActionRig(t, answerLLM(), nil)
	r.e.Observe(Line{Who: "Ana", Text: "Betty, what is the capital of France?"})
	rep := r.reply()
	if rep.Trigger != TriggerAddressed || !strings.HasPrefix(rep.Text, "It ships Friday.") {
		t.Fatalf("conversation %+v", rep)
	}
	if len(r.svc.List()) != 0 {
		t.Fatal("a question drafts nothing")
	}
}

// A draft submitted from a rule (no model) still names the asker and the
// meeting speech it came from.
func TestIntentRuleDraftKeepsExcerpt(t *testing.T) {
	r := newActionRig(t, nil, nil)
	r.e.Observe(Line{Who: "Ana", Text: "the lobby timeout is our biggest problem"})
	r.e.Observe(Line{Who: "Bo", Text: "Betty, open an issue for the lobby timeout"})
	if rep := r.reply(); rep.Trigger != TriggerAction {
		t.Fatalf("%+v", rep)
	}
	d := r.only()
	if !strings.Contains(d.Excerpt, "Bo: Betty, open an issue") || !strings.Contains(d.Excerpt, "Ana: the lobby timeout") {
		t.Fatalf("excerpt %q", d.Excerpt)
	}
}
