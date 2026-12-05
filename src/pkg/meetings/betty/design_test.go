package betty

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// Design collaboration, seeded from the live 1:1 design battery (Discord
// testing-betty, 2026-12-04): "Betty, I want to design a feature for hive
// commons. Let contributors claim issues directly from Discord." The turns
// after it were answered from retrieval ("I'm not sure - nothing in the
// hive's items covers this") and the final "summarize the design we just
// agreed on" found no design. These tests pin the design thread: context
// carried across turns, a running notes block, recall, no unsure fallback,
// and no Spek session or draft.

// TestDesignConversationCarriesContext: the second design turn sees the
// first one's decision in its prompt, and the design instructions and notes
// are attached.
func TestDesignConversationCarriesContext(t *testing.T) {
	llm := &fakeLLM{reply: func(_, prompt string) (string, error) {
		if strings.Contains(prompt, "what did we decide about the handler") {
			return `{"answer":"We decided one shared claim handler serves both the slash command and chat.","confidence":0.9,"design_notes":"One shared claim handler for both paths."}`, nil
		}
		return `{"answer":"Two options: one shared handler, or two paths behind a common interface. I'd recommend one handler.","confidence":0.8,"design_notes":"Use one shared claim handler for slash command and chat."}`, nil
	}}
	r := newRig(t, testSettings(), llm)
	r.e.Observe(Line{Who: "Ana", Text: "Betty, let's design the Discord claim feature. We'll use a shared claim handler both paths call into."})
	if rep := r.reply(); rep.Trigger != TriggerAddressed {
		t.Fatalf("design turn reply %+v", rep)
	}
	p1 := llm.last().prompt
	if !strings.Contains(p1, "Act as a design collaborator") || !strings.Contains(p1, "design_notes") {
		t.Fatalf("first design prompt lacks the design instructions:\n%s", p1)
	}

	r.e.Observe(Line{Who: "Ana", Text: "Betty, what did we decide about the handler?"})
	rep := r.reply()
	if rep.Trigger != TriggerAddressed {
		t.Fatalf("follow-up reply %+v", rep)
	}
	p2 := llm.last().prompt
	if !strings.Contains(p2, "shared claim handler") {
		t.Fatalf("the second design turn must carry the first's decision:\n%s", p2)
	}
	if !strings.Contains(p2, "Design notes so far") || !strings.Contains(p2, "Use one shared claim handler") {
		t.Fatalf("the running design notes must reach the model:\n%s", p2)
	}
	if hasUnsurePhrase(rep.Text) {
		t.Fatalf("a design answer must not fall back to unsure: %q", rep.Text)
	}
}

// TestDesignSummarizeReturnsAgreedItems: "summarize the design we just
// agreed on" is answered from the running notes, not a lookup, and needs no
// second model call.
func TestDesignSummarizeReturnsAgreedItems(t *testing.T) {
	llm := &fakeLLM{reply: func(string, string) (string, error) {
		return `{"answer":"I'd start with the slash command.","confidence":0.8,"design_notes":"Claims go through one shared handler for slash commands and chat."}`, nil
	}}
	r := newRig(t, testSettings(), llm)
	r.e.Observe(Line{Who: "Ana", Text: "Betty, design the Discord issue claim feature."})
	r.reply()
	if llm.n() != 1 {
		t.Fatalf("one design turn, one model call: %d", llm.n())
	}
	r.e.Observe(Line{Who: "Ana", Text: "Betty, summarize the design we just agreed on."})
	rep := r.reply()
	if !strings.Contains(rep.Text, "shared handler for slash commands and chat") {
		t.Fatalf("the summary must state the agreed item: %q", rep.Text)
	}
	if llm.n() != 1 {
		t.Fatalf("the summary is from the design notes, no model call: %d calls", llm.n())
	}
	if strings.Contains(rep.Text, "I don't see an actual design") || hasUnsurePhrase(rep.Text) {
		t.Fatalf("the summary must not claim no design was agreed: %q", rep.Text)
	}
}

// TestDesignOpinionNeverUnsure: a low-confidence design recommendation is
// stated as a recommendation, unhedged, and a turn with no model answer
// still offers a way forward instead of "I'm not sure about that one".
func TestDesignOpinionNeverUnsure(t *testing.T) {
	low := &fakeLLM{reply: func(string, string) (string, error) {
		return `{"answer":"I'd use one shared claim handler rather than two paths.","confidence":0.2}`, nil
	}}
	r := newRig(t, testSettings(), low)
	r.e.Observe(Line{Who: "Ana", Text: "Betty, who should approve a claim when the issue is sensitive?"})
	rep := r.reply()
	if !strings.Contains(rep.Text, "one shared claim handler") {
		t.Fatalf("the design answer %q", rep.Text)
	}
	if hasUnsurePhrase(rep.Text) || rep.Text == fallbackUnsure {
		t.Fatalf("a design opinion must not be hedged unsure: %q", rep.Text)
	}

	empty := &fakeLLM{reply: func(string, string) (string, error) {
		return `{"answer":"","confidence":0.9}`, nil
	}}
	r2 := newRig(t, testSettings(), empty)
	r2.e.Observe(Line{Who: "Ana", Text: "Betty, how would we test this before shipping it?"})
	rep2 := r2.reply()
	if rep2.Text == fallbackUnsure || hasUnsurePhrase(rep2.Text) {
		t.Fatalf("an empty design answer must not be the unsure fallback: %q", rep2.Text)
	}
	if !strings.Contains(rep2.Text, "constraints") {
		t.Fatalf("the design fallback offers a way forward: %q", rep2.Text)
	}
}

// TestDesignContextWindowIsBounded: the knob bounds how many substantive
// turns a design request sees.
func TestDesignContextWindowIsBounded(t *testing.T) {
	cfg := config.MeetingsPersonaConfig{DesignContextTurns: 2}.Resolve()
	if cfg.DesignContextTurns != 2 {
		t.Fatalf("resolved design_context_turns %d", cfg.DesignContextTurns)
	}
	s := SettingsFrom(cfg)
	if s.DesignTurns != 2 {
		t.Fatalf("settings DesignTurns %d", s.DesignTurns)
	}
	if d := SettingsFrom(config.MeetingsPersonaConfig{}.Resolve()); d.DesignTurns != DefaultDesignContextTurns {
		t.Fatalf("default design turns %d, want %d", d.DesignTurns, DefaultDesignContextTurns)
	}

	llm := &fakeLLM{}
	r := newRig(t, s, llm)
	r.e.Observe(Line{Who: "Ana", Text: "the first claim policy uses manual review"})
	r.e.Observe(Line{Who: "Ana", Text: "the second claim policy uses trust tiers"})
	r.e.Observe(Line{Who: "Ana", Text: "the third claim policy uses SLA timers"})
	r.e.Observe(Line{Who: "Ana", Text: "Betty, design the Discord claim policy."})
	r.reply()
	p := llm.last().prompt
	if strings.Contains(p, "manual review") {
		t.Fatalf("the context must drop a turn past the window:\n%s", p)
	}
	if !strings.Contains(p, "trust tiers") || !strings.Contains(p, "SLA timers") {
		t.Fatalf("the context must keep the last two turns:\n%s", p)
	}
}

// TestDesignTurnCreatesNoDraft: a design conversation creates no Spek
// session or action draft, even across follow-ups; an explicit request
// does.
func TestDesignTurnCreatesNoDraft(t *testing.T) {
	llm := &fakeLLM{}
	a := newActionRig(t, llm, nil)
	a.e.Observe(Line{Who: "Cy", Text: "Betty, design a feature for Discord claims."})
	if rep := a.reply(); rep.Trigger != TriggerAddressed {
		t.Fatalf("want a conversational answer, got %+v", rep)
	}
	a.e.Observe(Line{Who: "Cy", Text: "Betty, what questions do you have?"})
	a.reply()
	if n := len(a.svc.List()); n != 0 {
		t.Fatalf("a design conversation created %d drafts", n)
	}
	if a.created() != 0 {
		t.Fatal("nothing may be created")
	}
}

// "Summarize the design we just agreed on" after the live design battery
// (hivecommons/hive#21470, testing-betty 2026-12-04) came back as two notes
// cut mid-sentence ("chat-message claims need."). The summary names every
// agreed decision, including the person's own confirmation of her question,
// and ends on a whole sentence.
func TestDesignSummaryIsCompleteAndWhole(t *testing.T) {
	turn := 0
	llm := &fakeLLM{reply: func(string, string) (string, error) {
		turn++
		switch turn {
		case 1:
			return `{"answer":"Two options: claim by slash command only, or by slash command and chat.","confidence":0.8,` +
				`"clarify":"Should contributors be able to claim from both?",` +
				`"design_notes":"Open question: how to prevent double-claims between Discord and the GitHub UI.\nDecision: support claims from both the slash command and a chat message; chat-message claims need a confirmation step before they assign."}`, nil
		case 2:
			return `{"answer":"Then the slash command is primary and chat is the fallback.","confidence":0.8,` +
				`"clarify":"Who should approve claims on sensitive issues?",` +
				`"design_notes":"- Decision: the slash command is primary, chat is the fallback.\n- Decision: the bot checks the issue has no assignee before confirming a claim."}`, nil
		}
		return `{"answer":"Option B it is.","confidence":0.8,` +
			`"design_notes":"Decision: a maintainer must approve claims on sensitive issues (option B).\nTesting: unit-test the claim handler, then run a Discord sandbox battery.\nMVP: slash-command claims with the assignee check, no sensitive-issue flow yet."}`, nil
	}}
	r := newRig(t, testSettings(), llm)
	r.e.Observe(Line{Who: "Ana", Text: "Betty, I want to design a feature for hive commons. Let contributors claim issues directly from Discord."})
	r.reply()
	r.e.Observe(Line{Who: "Ana", Text: "Betty, yes, they should be able to claim from both."})
	r.reply()
	r.e.Observe(Line{Who: "Ana", Text: "Betty, a maintainer should sign off on sensitive ones."})
	r.reply()
	r.e.Observe(Line{Who: "Ana", Text: "Betty, summarize the design we just agreed on."})
	rep := r.reply()
	for _, want := range []string{"slash", "assignee", "approve", "double-claims", "confirmation step before they assign", "sandbox battery", "MVP", "Agreed: yes they should be able to claim from both"} {
		if !strings.Contains(rep.Text, want) {
			t.Errorf("the summary lacks %q: %q", want, rep.Text)
		}
	}
	if !strings.HasSuffix(rep.Text, ".") || strings.HasSuffix(rep.Text, "need.") {
		t.Fatalf("the summary must end on a whole sentence: %q", rep.Text)
	}
	if llm.n() != 3 {
		t.Fatalf("the summary is from the design notes, no model call: %d calls", llm.n())
	}
}

// A design note longer than its bound keeps its whole sentences.
func TestDesignNoteKeepsWholeSentences(t *testing.T) {
	var d designState
	long := "Decision: chat-message claims need a confirmation step before they assign. " + strings.Repeat("The confirmation names the issue and the claimant ", 6) + "and expires."
	d.addNote(long)
	if len(d.notes) != 1 || d.notes[0] != "Decision: chat-message claims need a confirmation step before they assign." {
		t.Fatalf("notes %q", d.notes)
	}
	d.addNote("decision: chat-message claims need a confirmation step before they assign.")
	if len(d.notes) != 1 {
		t.Fatalf("a repeated note is kept once: %q", d.notes)
	}
}

// Asked by voice, the design summary is posted whole in chat and she says
// so, instead of reading a clipped two-sentence summary aloud.
func TestDesignSummaryByVoiceGoesToChat(t *testing.T) {
	llm := &fakeLLM{reply: func(string, string) (string, error) {
		return `{"answer":"I'd start with the slash command.","confidence":0.8,"design_notes":"Decision: claims start with the slash command.\nDecision: check the issue has no assignee first."}`, nil
	}}
	r := newRig(t, testSettings(), llm)
	r.e.Observe(Line{Who: "Ana", Text: "Betty, design the Discord issue claim feature."})
	r.reply()
	r.e.Observe(Line{Who: "Ana", Text: "Betty, summarize the design we just agreed on.", Spoken: true})
	rep := r.reply()
	for rep.Trigger != TriggerAddressed {
		rep = r.reply()
	}
	if rep.Kind != KindVoice || rep.Spoken != designSummarySpoken {
		t.Fatalf("a spoken summary request says the summary is in chat: %+v", rep)
	}
	if !strings.Contains(rep.Text, "slash command") || !strings.Contains(rep.Text, "assignee") {
		t.Fatalf("the chat summary carries every note: %q", rep.Text)
	}
}

// After the design thread, an unrelated question (the weather, then a
// general follow-up) gets no design context or notes (hivecommons/hive#21474):
// the conversation moved on, so the follow-up is not read as a design turn.
func TestDesignContextDoesNotLeakAfterTopicChange(t *testing.T) {
	llm := &fakeLLM{reply: func(string, string) (string, error) {
		return `{"answer":"I'd start with the slash command.","confidence":0.8,"design_notes":"Decision: claims start with the slash command."}`, nil
	}}
	weather := fakeRetriever{hits: []Snippet{{Source: SourceOpenMeteo, Title: "Weather in Boston", Text: "8 celsius and clear."}}}
	r := newRig(t, testSettings(), llm, weather)
	r.e.Observe(Line{Who: "Ana", Text: "Betty, design the Discord issue claim feature."})
	r.reply()
	r.e.Observe(Line{Who: "Ana", Text: "Betty, what's the weather in Boston?"})
	r.reply()
	if p := llm.last().prompt; strings.Contains(p, "Design notes so far") || strings.Contains(p, "Act as a design collaborator") {
		t.Fatalf("a weather question got the design context:\n%s", p)
	}
	r.e.Observe(Line{Who: "Ana", Text: "Betty, how long does the release take?"})
	r.reply()
	if p := llm.last().prompt; strings.Contains(p, "Design notes so far") || strings.Contains(p, "Act as a design collaborator") {
		t.Fatalf("a question after the topic changed got the design context:\n%s", p)
	}
	r.e.Observe(Line{Who: "Ana", Text: "Betty, what did we decide about the design?"})
	rep := r.reply()
	if p := llm.last().prompt; !strings.Contains(p, "Design notes so far") || hasUnsurePhrase(rep.Text) {
		t.Fatalf("naming the design again reopens the thread:\n%s", p)
	}
}
