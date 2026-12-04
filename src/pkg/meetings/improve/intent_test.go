package improve

import "testing"

// The utterances are from hive's hive meeting mtg-4ce67ce96257 (2026-12-04),
// whose turn signals all landed on "chat".
func TestClassifyIntentFromTranscript(t *testing.T) {
	for _, tc := range []struct {
		utterance string
		want      string
	}{
		// A real question, asked of her by name.
		{"Betty, tell me about the Plaud integration with hive.", IntentQuestion},
		// A bare place fragment: text alone cannot tell it is part of the
		// weather question, so the shared classifier leaves it chat and the
		// engine promotes it while it answers her clarifying question
		// (betty turnIntent).
		{"Carmel, New York.", IntentChat},
		// A farewell.
		{"Bye-bye.", IntentChat},
	} {
		if got := ClassifyIntent(tc.utterance); got != tc.want {
			t.Errorf("ClassifyIntent(%q) = %q, want %q", tc.utterance, got, tc.want)
		}
	}
}

func TestClassifyIntentQuestions(t *testing.T) {
	for _, utterance := range []string{
		"And what's the weather in...",
		"Betty, can you tell us more about the integration with Obsidian and Hive?",
		"Betty, how do I deploy the operator?",
		"and what's the weather in carmel new york",
		"show me the release schedule",
		"what's up with the build",
	} {
		if got := ClassifyIntent(utterance); got != IntentQuestion {
			t.Errorf("ClassifyIntent(%q) = %q, want %q", utterance, got, IntentQuestion)
		}
	}
}

func TestClassifyIntentActions(t *testing.T) {
	for _, utterance := range []string{
		"Betty, let's start a design session.",
		"open an issue about the lobby timeout",
		"can you draft a note about the retro",
	} {
		if got := ClassifyIntent(utterance); got != IntentAction {
			t.Errorf("ClassifyIntent(%q) = %q, want %q", utterance, got, IntentAction)
		}
	}
}

// Small talk stays chat even when it carries a question mark, and chatter
// with no ask is chat.
func TestClassifyIntentChat(t *testing.T) {
	for _, utterance := range []string{
		"Hey James, how are you? I'm just-",
		"Interesting. How are you, James?",
		"Sorry.",
		"Hello.",
		"Thanks.",
		"betty, you suck",
		"Let's see, she just thought we invoke turtles.",
	} {
		if got := ClassifyIntent(utterance); got != IntentChat {
			t.Errorf("ClassifyIntent(%q) = %q, want %q", utterance, got, IntentChat)
		}
	}
}

func TestIsSmallTalkTranscript(t *testing.T) {
	for _, utterance := range []string{
		"Hey James, how are you? I'm just-",
		"Interesting. How are you, James?",
		"Bye-bye.",
		"Sorry.",
		"Hello.",
		"Okay. All right, let's go.",
	} {
		if !IsSmallTalk(utterance) {
			t.Errorf("IsSmallTalk(%q) = false, want true", utterance)
		}
	}
	for _, utterance := range []string{
		"Betty, tell me about the Plaud integration with hive.",
		"Carmel, New York.",
		"Betty, can you tell us more about the integration with Obsidian and Hive?",
		"the deploy failed",
		// Function words alone are not small talk.
		"is it good",
	} {
		if IsSmallTalk(utterance) {
			t.Errorf("IsSmallTalk(%q) = true, want false", utterance)
		}
	}
}
