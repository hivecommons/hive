package github

import (
	"strings"
	"testing"
)

// An issue that already holds the code to write is its own grade: every model
// does well on it, so it says little about the model.
func TestGradeIssueSpecificationCodeGiven(t *testing.T) {
	block := func(lang string, lines int) string {
		return "```" + lang + "\n" + strings.Repeat("x := 1\n", lines) + "```\n"
	}
	for _, tc := range []struct {
		name, body, want string
	}{
		{"20 lines of Go", "Fix it.\n\n" + block("go", 20), "code_given"},
		{"two blocks add up", block("go", 12) + "\nand\n\n" + block("js", 8), "code_given"},
		{"indented in a list", "1. Do this:\n\n   ```go\n" + strings.Repeat("   x := 1\n", 20) + "   ```\n", "code_given"},
		{"wins over acceptance criteria", "## Acceptance criteria\n\n" + block("diff", 25), "code_given"},
		{"19 lines", block("go", 19), IssueSpecPartial},
		{"commands and logs are not the code", block("bash", 200) + "\n" + block("", 200), IssueSpecPartial},
	} {
		if got := GradeIssueSpecification(tc.body); got != tc.want {
			t.Errorf("%s: grade = %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := NormalizeIssueSpecification(" Code_Given "); got != "code_given" {
		t.Errorf("normalized = %q, want code_given", got)
	}
}
