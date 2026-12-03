package meetings

import "testing"

// SpeechText is what a meeting hears. These are the live-test failures that
// shaped it: a pronoun parenthetical read as "she slash her", a bare F read
// as nothing or "see", a slash read as a pause, and a link read as its URL.

func TestSpeechSuiteNormalization(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		// Temperatures: the unit is spelled out only after a digit.
		{"fahrenheit no space", "It is 68F outside.", "It is 68 fahrenheit outside."},
		{"fahrenheit with space", "It is 68 F outside.", "It is 68 fahrenheit outside."},
		{"fahrenheit degree sign", "It is 68°F outside.", "It is 68 fahrenheit outside."},
		{"fahrenheit degree and space", "It is 68 °F outside.", "It is 68 fahrenheit outside."},
		{"lowercase f is not a unit marker", "It is 68f outside.", "It is 68f outside."},
		{"fahrenheit decimal", "Temperature 98.6F today.", "Temperature 98.6 fahrenheit today."},
		{"fahrenheit at end", "It is 100°F.", "It is 100 fahrenheit."},
		{"fahrenheit before comma", "It is 68F, they said.", "It is 68 fahrenheit, they said."},
		{"celsius no space", "It is 20C outside.", "It is 20 celsius outside."},
		{"celsius with space", "It is 20 C outside.", "It is 20 celsius outside."},
		{"celsius degree sign", "It is 20°C outside.", "It is 20 celsius outside."},
		{"celsius degree and space", "High 20° C today.", "High 20 celsius today."},
		{"celsius decimal", "It is 20.5C.", "It is 20.5 celsius."},
		{"negative celsius", "It is -16C.", "It is -16 celsius."},
		{"negative fahrenheit", "It was -4F overnight.", "It was -4 fahrenheit overnight."},
		{"vitamin C is not celsius", "Take vitamin C.", "Take vitamin C."},
		{"vitamin C beside celsius", "Vitamin C and 20C.", "Vitamin C and 20 celsius."},
		{"F-16 is not fahrenheit", "Take F-16s.", "Take F-16s."},
		{"C-3PO is not celsius", "C-3PO is here.", "C-3PO is here."},
		{"F alone", "Grade F.", "Grade F."},
		{"unit letter inside a number is untouched", "Model 68F2 ships.", "Model 68F2 ships."},
		// References: "#123" is "number 123", never "hash".
		{"issue reference", "See #123.", "See number 123."},
		{"two references", "See #1 and #22.", "See number 1 and number 22."},
		{"reference with a word", "PR #123 is open.", "PR number 123 is open."},
		{"owner/repo reference", "hivecommons/hive#18679 landed.", "number 18679 landed."},
		// Links and markdown.
		{"markdown link says its text", "Read [the RFC](https://x.y).", "Read the RFC."},
		{"bare https link", "Docs at https://example.com/a?b=c now.", "Docs at a link now."},
		{"bare www link", "Go to www.example.com/x now.", "Go to a link now."},
		{"link then words", "See https://x.y now.", "See a link now."},
		{"bold", "**Done** now.", "Done now."},
		{"bold with underscores", "That is __important__.", "That is important."},
		{"code", "Run `make test`.", "Run make test."},
		{"strikethrough", "~~gone~~ now.", "gone now."},
		{"heading", "## Heading", "Heading"},
		{"bullets", "- first\n- second", "first second"},
		{"numbered list", "1. one\n2. two", "one two"},
		{"block quote", "> quoted words", "quoted words"},
		// Slashes.
		{"numbers slash and", "40/12 open items.", "40 and 12 open items."},
		{"words slash or", "issues/PRs are open.", "issues or PRs are open."},
		{"spaced words slash", "issues / PRs", "issues or PRs"},
		{"acronym slash", "TCP/IP works.", "TCP or IP works."},
		{"date-like slash", "24/7 support.", "24 and 7 support."},
		{"and/or", "and/or", "and or or"},
		// Emoji and pronouns.
		{"emoji alone", "🎉", ""},
		{"emoji after a word", "Done 🎉", "Done"},
		{"emoji with a skin tone", "👍🏽 yes", "yes"},
		{"emoji between words", "a🚀b", "ab"},
		{"pronoun parenthetical", "Hi (she/her) there.", "Hi there."},
		{"they pronoun parenthetical", "They (they/them) left.", "They left."},
		{"spaced pronoun parenthetical", "Betty (he / him) Bee.", "Betty Bee."},
		// Whitespace.
		{"runs of spaces", "a    b", "a b"},
		{"newlines", "a\n\nb", "a b"},
		{"leading and trailing space", "  hello  ", "hello"},
		// No rule touches these.
		{"plain text", "the release ships on Friday", "the release ships on Friday"},
		{"percent", "50% off", "50% off"},
		{"currency", "$12.50 each", "$12.50 each"},
		{"a mid-sentence dash is not a list", "text - more", "text - more"},
		{"empty", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := SpeechText(c.in); got != c.want {
				t.Fatalf("SpeechText(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

// Everything SpeechText returns is safe to hand a speech synthesizer: no
// URLs, no Markdown control characters and no emoji remain.
func TestSpeechSuiteOutputIsSpeakable(t *testing.T) {
	inputs := []string{
		"**[open PRs](#12)** at https://github.com/hivecommons/hive/pull/12 🎉",
		"- issue #3\n- issue #4\n\nSee [docs](https://docs.example/x) (she/her)",
		"Temperature: 68°F then 20°C, 40/12 split 👍🏽",
	}
	for _, in := range inputs {
		got := SpeechText(in)
		for _, bad := range []string{"http", "www.", "**", "`", "#", "[", "]", "🎉", "👍", "she/her"} {
			if containsSubstring(got, bad) {
				t.Errorf("SpeechText(%q) = %q still contains %q", in, got, bad)
			}
		}
	}
}

func containsSubstring(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
