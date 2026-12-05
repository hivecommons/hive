package betty

import "testing"

// A line that mixes a closing acknowledgement, thanks and a farewell, with or
// without the persona's name, is still social: it takes the chit-chat path
// with no ack and no model call (hive meeting mtg-caf2e93745b8, 2026-12-04).
func TestChitChatKindOfMultiClause(t *testing.T) {
	e := New(testSettings(), Deps{})
	cases := map[string]chitChat{
		"That's all I needed. Thanks Betty, goodbye!": chitFarewell,
		"Thanks, that was funny.":                     chitThanks,
		"Goodbye!":                                    chitFarewell,
		"Thanks!":                                     chitThanks,
		"Thanks Betty, goodbye!":                      chitFarewell,
		// A real request survives the thanks.
		"Thanks - now what's the weather in Raleigh?": chitNone,
		"Thanks, what's the weather in Raleigh?":      chitNone,
		"Thanks for the help":                         chitNone,
		// The exact farewell from the live 1:1 design battery
		// (2026-12-04): a closing remark the classifier did not know plus
		// thanks and a farewell is social, not a request.
		"Thanks Betty, that's enough for today. Goodbye.": chitFarewell,
		"That's enough for today.":                        chitThanks,
	}
	for text, want := range cases {
		if got := e.chitChatKindOf(text); got != want {
			t.Errorf("chitChatKindOf(%q) = %v, want %v", text, got, want)
		}
	}
}

// In a 1:1 the combined farewell gets the one fixed goodbye line: no ack and
// no model call, exactly like a bare "bye-bye".
func TestCombinedFarewellAndThanksIsChitChat(t *testing.T) {
	llm := &fakeLLM{}
	r := newRig(t, oneOnOneSettings(), llm)
	r.e.ObserveParticipants([]string{"andy"})
	if rep := r.reply(); rep.Trigger != TriggerMode {
		t.Fatalf("mode note %+v", rep)
	}
	r.e.Observe(Line{Who: "andy", Text: "That's all I needed. Thanks Betty, goodbye!", Spoken: true})
	rep := r.reply()
	if rep.Trigger != TriggerAddressed || rep.Kind != KindVoice || rep.Text != phrasesFor("en").goodbyeLine() {
		t.Fatalf("the combined farewell must be the fixed goodbye: %+v", rep)
	}
	r.none(testWait)
	if llm.n() != 0 {
		t.Fatalf("the goodbye must not call the model: %d calls", llm.n())
	}
}

// The design battery's exact farewell gets one light goodbye, with no ack
// and no model call: the deployed hive predated the chit-chat fix and acked
// it ("Let me check on that." then "Sounds good, goodbye for now!").
func TestDesignBatteryFarewellIsChitChat(t *testing.T) {
	llm := &fakeLLM{}
	r := newRig(t, oneOnOneSettings(), llm)
	r.e.ObserveParticipants([]string{"andy"})
	if rep := r.reply(); rep.Trigger != TriggerMode {
		t.Fatalf("mode note %+v", rep)
	}
	r.e.Observe(Line{Who: "andy", Text: "Thanks Betty, that's enough for today. Goodbye.", Spoken: true})
	rep := r.reply()
	if rep.Trigger == TriggerAck {
		t.Fatalf("a farewell must not be acked: %+v", rep)
	}
	if rep.Trigger != TriggerAddressed || rep.Kind != KindVoice || rep.Text != phrasesFor("en").goodbyeLine() {
		t.Fatalf("want the fixed goodbye, got %+v", rep)
	}
	r.none(testWait)
	if llm.n() != 0 {
		t.Fatalf("the farewell must not call the model: %d calls", llm.n())
	}
}
