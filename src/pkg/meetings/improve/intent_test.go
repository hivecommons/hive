package improve

import "testing"

// The utterances are from hive's hive meeting mtg-4ce67ce96257 (2026-12-04),
// whose turn signals all landed on "chat".
func TestClassifyRequestFromTranscript(t *testing.T) {
	for _, tc := range []struct {
		utterance string
		want      string
	}{
		// A real question, asked of her by name.
		{"Betty, tell me about the Plaud integration with hive.", IntentQuestion},
		// A bare place fragment: text alone cannot tell it is part of the
		// weather question, so the classifier leaves it chat and the
		// engine promotes it while it answers her clarifying question
		// (betty turnIntent).
		{"Carmel, New York.", IntentChat},
	} {
		if got := ClassifyRequest(tc.utterance); got != tc.want {
			t.Errorf("ClassifyRequest(%q) = %q, want %q", tc.utterance, got, tc.want)
		}
	}
}

func TestClassifyRequestQuestions(t *testing.T) {
	for _, utterance := range []string{
		"And what's the weather in...",
		"Betty, can you tell us more about the integration with Obsidian and Hive?",
		"Betty, how do I deploy the operator?",
		"and what's the weather in carmel new york",
		"show me the release schedule",
		"what's up with the build",
	} {
		if got := ClassifyRequest(utterance); got != IntentQuestion {
			t.Errorf("ClassifyRequest(%q) = %q, want %q", utterance, got, IntentQuestion)
		}
	}
}

func TestClassifyRequestActions(t *testing.T) {
	for _, utterance := range []string{
		"Betty, let's start a design session.",
		"open an issue about the lobby timeout",
		"can you draft a note about the retro",
	} {
		if got := ClassifyRequest(utterance); got != IntentAction {
			t.Errorf("ClassifyRequest(%q) = %q, want %q", utterance, got, IntentAction)
		}
	}
}

// A line with no ask is chat.
func TestClassifyRequestChat(t *testing.T) {
	for _, utterance := range []string{
		"betty, you suck",
		"Let's see, she just thought we invoke turtles.",
	} {
		if got := ClassifyRequest(utterance); got != IntentChat {
			t.Errorf("ClassifyRequest(%q) = %q, want %q", utterance, got, IntentChat)
		}
	}
}
