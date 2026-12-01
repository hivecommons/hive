package issueshape

import (
	"strings"
	"testing"
)

func TestReportError(t *testing.T) {
	t.Setenv("HIVE_ISSUE_MIN_TITLE_LENGTH", "")
	t.Setenv("HIVE_ISSUE_MIN_BODY_LENGTH", "")
	for _, tc := range []struct {
		name, title, body, want string
	}{
		{"probe", "x", "x", "title"},
		{"tagged probe", "[scanner] x", strings.Repeat("a", 20), "placeholder"},
		{"test placeholder", "TEST", strings.Repeat("a", 20), "placeholder"},
		{"foo placeholder", "foo", strings.Repeat("a", 20), "placeholder"},
		{"short title", "1234567", strings.Repeat("a", 20), "title"},
		{"short body", "12345678", strings.Repeat("a", 19), "body"},
		{"whitespace body", "12345678", "   x   ", "body"},
		{"unicode boundary", "éééééééé", strings.Repeat("界", 20), ""},
		{"normal", "[scanner] A broken issue relay", "The relay files an empty report.", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ReportError(tc.title, tc.body)
			if tc.want == "" && got != "" || tc.want != "" && !strings.Contains(got, tc.want) {
				t.Fatalf("ReportError() = %q, want containing %q", got, tc.want)
			}
		})
	}
}

func TestReportErrorConfiguredMinimums(t *testing.T) {
	t.Setenv("HIVE_ISSUE_MIN_TITLE_LENGTH", "3")
	t.Setenv("HIVE_ISSUE_MIN_BODY_LENGTH", "4")
	if got := ReportError("bug", "oops"); got != "" {
		t.Fatalf("configured minimums rejected report: %s", got)
	}
	if got := ReportError("foo", "oops"); !strings.Contains(got, "placeholder") {
		t.Fatalf("placeholder accepted: %q", got)
	}
	t.Setenv("HIVE_ISSUE_MIN_TITLE_LENGTH", "-1")
	if got := ReportError("bug", "oops"); !strings.Contains(got, "8") {
		t.Fatalf("invalid setting did not use default: %q", got)
	}
}
