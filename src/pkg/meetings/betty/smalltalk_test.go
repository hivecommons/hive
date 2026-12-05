package betty

import (
	"testing"

	"github.com/hivecommons/hive/pkg/meetings/improve"
)

// The utterances are from hive meeting mtg-4ce67ce96257 (2026-12-04).
func TestSmallTalkTranscript(t *testing.T) {
	for _, utterance := range []string{
		"Hey James, how are you? I'm just-",
		"Interesting. How are you, James?",
		"Bye-bye.",
		"Betty, bye-bye.",
		"Sorry.",
		"Hello.",
		"Thanks.",
		"Okay. All right, let's go.",
	} {
		if !isSmallTalk(utterance) {
			t.Errorf("isSmallTalk(%q) = false, want true", utterance)
		}
		if got := classifyIntent(utterance); got != improve.IntentChat {
			t.Errorf("classifyIntent(%q) = %q, want chat", utterance, got)
		}
	}
	for _, utterance := range []string{
		"Betty, tell me about the Plaud integration with hive.",
		"Carmel, New York.",
		"Betty, can you tell us more about the integration with Obsidian and Hive?",
		"the deploy failed",
		"hello, what's the weather in Carmel",
		"is it good",
		"betty, you suck",
	} {
		if isSmallTalk(utterance) {
			t.Errorf("isSmallTalk(%q) = true, want false", utterance)
		}
	}
}

func TestClassifyIntentTranscript(t *testing.T) {
	for utterance, want := range map[string]string{
		"Betty, tell me about the Plaud integration with hive.": improve.IntentQuestion,
		"Carmel, New York.":                    improve.IntentChat,
		"Betty, let's start a design session.": improve.IntentAction,
		"Hello, what's the weather in Carmel?": improve.IntentQuestion,
	} {
		if got := classifyIntent(utterance); got != want {
			t.Errorf("classifyIntent(%q) = %q, want %q", utterance, got, want)
		}
	}
}
