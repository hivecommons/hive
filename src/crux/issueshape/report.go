package issueshape

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	minTitleEnv     = "HIVE_ISSUE_MIN_TITLE_LENGTH"
	minBodyEnv      = "HIVE_ISSUE_MIN_BODY_LENGTH"
	defaultMinTitle = 8
	defaultMinBody  = 20
)

// ReportError validates agent-submitted issue content before authorization.
// Lengths count Unicode characters after trimming and excluding the filer tag.
func ReportError(title, body string) string {
	title = StripAgentPrefix(title)
	switch strings.ToLower(title) {
	case "x", "test", "foo":
		return "issue title is a placeholder; say what is wrong in a sentence"
	}
	if n := reportMinimum(minTitleEnv, defaultMinTitle); utf8.RuneCountInString(title) < n {
		return fmt.Sprintf("issue title must contain at least %d characters; say what is wrong in a sentence", n)
	}
	if n := reportMinimum(minBodyEnv, defaultMinBody); utf8.RuneCountInString(strings.TrimSpace(body)) < n {
		return fmt.Sprintf("issue body must contain at least %d characters; describe the problem and its evidence", n)
	}
	return ""
}

func reportMinimum(name string, fallback int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil && n > 0 {
		return n
	}
	return fallback
}
