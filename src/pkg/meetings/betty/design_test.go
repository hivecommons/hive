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

// designBatteryReplies are the model's answers to the 20:55 EST live design
// battery, seeded with the design notes the live run produced: one open
// question first, then the decisions the meeting made.
var designBatteryReplies = []string{
	`{"answer":"Sure: start with how a claim maps to an issue.","confidence":0.8,"design_notes":"Start with how a claim maps to an actionable issue."}`,
	`{"answer":"Does a Discord claim need an existing hive issue, or can it create one?","confidence":0.8,"design_notes":"Open question: does claiming via Discord require the issue to already be hive-tracked, or can claims spawn new issues?"}`,
	`{"answer":"Good, both routes can call one claim function.","confidence":0.8,"design_notes":"Both slash command and chat call one shared claim function."}`,
	`{"answer":"Type /claim 123 or reply claim this on the issue thread.","confidence":0.8,"design_notes":"Contributor UX: /claim 123 or reply claim this; lock emoji."}`,
	`{"answer":"Cap active claims per contributor in the shared claim function.","confidence":0.8,"design_notes":"Cap active claims per contributor in the shared claim function."}`,
	`{"answer":"Two risks: a race on simultaneous claims, and GitHub sync lag.","confidence":0.8,"design_notes":"Risks: atomic lock for concurrent claims; GitHub sync lag."}`,
	`{"answer":"Gate it on trust tier.","confidence":0.8,"design_notes":"Trust-tier gating: route sensitive claims to approval."}`,
	`{"answer":"Unit-test the claim/lock race, then a scripted concurrent test.","confidence":0.8,"design_notes":"Testing: unit-test the claim/lock race, then two fake users."}`,
	`{"answer":"Start with the shared claim/lock function plus the slash command only.","confidence":0.8,"design_notes":"MVP: shared claim/lock plus the slash command only."}`,
}

// designBatteryTurns are the person's 9 answered turns of the 20:55 EST
// battery, in order (the summary and farewell follow).
var designBatteryTurns = []string{
	"Betty, I want to design a feature for hive commons. Let contributors claim issues directly from Discord. Can you help me think it through?",
	"What questions do you have for me?",
	"Yes, they should be able to claim from a slash command and from a chat message.",
	"What would the user experience be from the contributor's side?",
	"How should we make sure someone cannot claim two issues at once?",
	"What are the risks or failure modes you see?",
	"Who should approve a claim when the issue is sensitive?",
	"How would we test this before shipping it?",
	"What should we build first, the smallest useful version?",
}

// designBatteryLLM answers the battery turns in order.
func designBatteryLLM() *fakeLLM {
	i := 0
	return &fakeLLM{reply: func(_, _ string) (string, error) {
		if i >= len(designBatteryReplies) {
			return `{"answer":"ok","confidence":0.8}`, nil
		}
		r := designBatteryReplies[i]
		i++
		return r, nil
	}}
}

// TestDesignBatterySummaryDecisionFirst (#21470): after the 20:55 EST live
// battery the summary names every decision the meeting made (one shared
// claim function, the active-claims cap, trust-tier gating, the MVP and the
// slash command) before the one open question, ends on a whole sentence and
// never claims the rest is in chat when there is no rest.
func TestDesignBatterySummaryDecisionFirst(t *testing.T) {
	r := oneOnOneRig(t, oneOnOneSettings(), designBatteryLLM())
	for _, text := range designBatteryTurns {
		r.e.Observe(Line{Who: "Ana", Text: text})
		if rep := r.reply(); rep.Trigger != TriggerAddressed {
			t.Fatalf("turn %q -> %+v", text, rep)
		}
	}
	// The exact confirmation sentence is a Decision note in the person's
	// own words, not only the model's paraphrase.
	var decision string
	for _, n := range r.e.design.notes {
		if strings.HasPrefix(n, designDecisionPrefix) && strings.Contains(n, "slash command and from a chat message") {
			decision = n
		}
	}
	if decision == "" {
		t.Fatalf("the confirmation was not recorded as a decision: %q", r.e.design.notes)
	}

	r.e.Observe(Line{Who: "Ana", Text: "Great, summarize the design we just agreed on."})
	rep := r.reply()
	low := strings.ToLower(rep.Text)
	for _, want := range []string{"shared claim", "cap active claims", "trust", "mvp", "slash"} {
		if !strings.Contains(low, want) {
			t.Fatalf("the summary must name %q: %q", want, rep.Text)
		}
	}
	if strings.Contains(low, "rest in chat") {
		t.Fatalf("the summary must not claim the rest is in chat: %q", rep.Text)
	}
	if end := strings.TrimSpace(rep.Text); end == "" || !strings.ContainsRune(".?!", rune(end[len(end)-1])) {
		t.Fatalf("the summary must end on a whole sentence: %q", rep.Text)
	}
	if open := strings.Index(low, "open question"); open < 0 || strings.Index(low, "shared claim") > open {
		t.Fatalf("decisions must come before the open question: %q", rep.Text)
	}
}

// TestDesignSummaryKeepsFullTextBesideSpokenForm (#21470): asked by voice,
// the spoken summary is a brief and the full summary (every decision) is
// the chat text. The live battery posted the clipped spoken form as the
// whole record, so its chat copy held one open question and no decision.
func TestDesignSummaryKeepsFullTextBesideSpokenForm(t *testing.T) {
	r := oneOnOneRig(t, oneOnOneSettings(), designBatteryLLM())
	for _, text := range designBatteryTurns {
		r.e.Observe(Line{Who: "Ana", Text: text})
		r.reply()
	}
	r.e.Observe(Line{Who: "Ana", Text: "Great, summarize the design we just agreed on.", Spoken: true})
	rep := r.reply()
	if rep.Kind != KindVoice || rep.Spoken == "" {
		t.Fatalf("a voice summary carries a spoken form: %+v", rep)
	}
	if len([]rune(rep.Spoken)) > VoiceMaxChars {
		t.Fatalf("the spoken form stays within the voice cap: %q", rep.Spoken)
	}
	low := strings.ToLower(rep.Text)
	for _, want := range []string{"shared claim", "cap active claims", "trust", "mvp", "slash"} {
		if !strings.Contains(low, want) {
			t.Fatalf("the chat summary must name every decision %q: %q", want, rep.Text)
		}
	}
	if strings.Contains(low, "rest in chat") {
		t.Fatalf("the chat summary must not claim the rest is in chat: %q", rep.Text)
	}
}

// TestDesignDecisionFromAnswerShapes (#21470): a decision is recorded from
// the person's answer to her question whether it is a short confirmation,
// an option pick ("B", "the second one, slash first") or a plain statement.
func TestDesignDecisionFromAnswerShapes(t *testing.T) {
	// Each answer ends with her question back, so the next statement is its
	// answer whatever words it uses.
	asked := `{"answer":"Which do you prefer?","confidence":0.8,"design_notes":"Options: A two paths, B one shared function."}`
	llm := &fakeLLM{reply: func(_, _ string) (string, error) {
		return asked, nil
	}}
	r := newRig(t, testSettings(), llm)
	r.e.Observe(Line{Who: "Ana", Text: "Betty, design the Discord claim flow."})
	r.reply()

	for _, turn := range []string{"Betty, B", "Betty, the second one, slash first", "Betty, cap it at three active claims per person"} {
		r.e.Observe(Line{Who: "Ana", Text: turn})
		r.reply()
	}
	notes := strings.ToLower(strings.Join(r.e.design.notes, " | "))
	for _, want := range []string{"decision: picked b", "decision: the second one, slash first", "decision: cap it at three active claims per person"} {
		if !strings.Contains(notes, want) {
			t.Fatalf("missing decision %q in %q", want, notes)
		}
	}
}
