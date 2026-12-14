package gfi

import "testing"

// The marker counts on a line of its own, outside code, and only on an
// issue a bot or App account opened (hivecommons/hive#21670).
func TestClosesOnNextRun(t *testing.T) {
	const bot = "github-actions[bot]"
	cases := []struct {
		name   string
		author string
		body   string
		want   bool
	}{
		{"marker line from a workflow", bot, "Scheduled run failed.\n\n" + ClosesOnNextRunMarker + "\n", true},
		{"whitespace variant, CRLF", "my-app[BOT]", "x\r\n  <!--   hive:closes-on-next-run   -->\r\ny", true},
		{"a person cannot use it", "someone", ClosesOnNextRunMarker, false},
		{"no marker", bot, "Scheduled run failed.", false},
		{"inside a sentence", bot, "write " + ClosesOnNextRunMarker + " to opt in", false},
		{"inline code span", bot, "`" + ClosesOnNextRunMarker + "`", false},
		{"code span across lines", bot, "``\n" + ClosesOnNextRunMarker + "\n``", false},
		{"fenced block", bot, "```\n" + ClosesOnNextRunMarker + "\n```", false},
		{"tilde fence", bot, "~~~md\n" + ClosesOnNextRunMarker + "\n~~~", false},
		{"indented code", bot, "text\n\n    " + ClosesOnNextRunMarker, false},
		{"after a closed fence", bot, "```\ncode\n```\n" + ClosesOnNextRunMarker, true},
		{"unclosed backtick is literal", bot, "a ` b\n" + ClosesOnNextRunMarker, true},
	}
	for _, tc := range cases {
		if got := ClosesOnNextRun(tc.author, tc.body); got != tc.want {
			t.Errorf("%s: ClosesOnNextRun = %v, want %v", tc.name, got, tc.want)
		}
	}
}
