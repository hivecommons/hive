package github

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// hivecommons/hive#26730: the squash of #26674 landed on the base branch with
// a model as second signer. A message hive composes drops a Signed-off-by
// naming an AI tool whenever a real sign-off stays, and says which commit and
// which line.

const (
	testLaneSignoff  = "Signed-off-by: scanner <280983584+hivecommons-hive[bot]@users.noreply.github.com>"
	testHumanSignoff = "Signed-off-by: Claude Dupont <claude.dupont@example.com>"
	testToolSignoff  = "Signed-off-by: Claude Opus 5.5 <noreply@anthropic.com>"
	testBareTool     = "Signed-off-by: Claude Code"
	testToolCoauthor = "Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
)

func commitWithSHA(sha, msg string) *gh.RepositoryCommit {
	rc := commitWithMessage(msg)
	rc.SHA = gh.Ptr(sha)
	return rc
}

func captureDefaultLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func TestSquashMessageDropsToolSignoffBesideARealOne(t *testing.T) {
	logs := captureDefaultLog(t)
	commits := []*gh.RepositoryCommit{
		commitWithSHA("aaa111", "fix: one\n\nWhy.\n\n"+testToolSignoff+"\n\n"+testToolCoauthor+"\n"+testLaneSignoff),
		commitWithSHA("bbb222", "fix: two\n\n"+testBareTool+"\n"+testHumanSignoff),
	}
	for name, msg := range map[string]string{
		"credit message": squashCreditMessage(commits, nil),
		"rebuilt default": func() string {
			got, err := squashSignoffMessage(commits, "")
			if err != nil {
				t.Fatalf("squashSignoffMessage: %v", err)
			}
			return got
		}(),
	} {
		for _, banned := range []string{testToolSignoff, testBareTool, testToolCoauthor, "anthropic.com"} {
			if strings.Contains(msg, banned) {
				t.Errorf("%s still carries %q:\n%s", name, banned, msg)
			}
		}
		for _, kept := range []string{testLaneSignoff, testHumanSignoff, "* fix: one", "* fix: two"} {
			if !strings.Contains(msg, kept) {
				t.Errorf("%s lost %q:\n%s", name, kept, msg)
			}
		}
	}
	for _, want := range []string{
		`commit=aaa111 line="` + testToolSignoff + `"`,
		`commit=aaa111 line="` + testToolCoauthor + `"`,
		`commit=bbb222 line="` + testBareTool + `"`,
		`surface="squash message"`,
	} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log does not name %s:\n%s", want, logs.String())
		}
	}
	if strings.Contains(logs.String(), "Dupont") {
		t.Errorf("a person's sign-off was logged as removed:\n%s", logs.String())
	}
}

// A tool's sign-off that is the only one on the branch stays: removing it
// would land an unsigned commit, and the DCO checks are the ones to judge it.
func TestSquashMessageKeepsAToolSignoffThatIsTheOnlyOne(t *testing.T) {
	commits := []*gh.RepositoryCommit{commitWithSHA("ccc333", "fix: one\n\nWhy.\n\n"+testToolSignoff+"\n"+testToolCoauthor)}
	if branchKeepsSignoffWithoutTools(commits) {
		t.Fatal("a branch signed only by a tool was read as carrying a real sign-off")
	}
	got, err := squashSignoffMessage(commits, "")
	if err != nil {
		t.Fatalf("squashSignoffMessage: %v", err)
	}
	if !strings.Contains(got, testToolSignoff) || strings.Contains(got, testToolCoauthor) {
		t.Fatalf("want the only sign-off kept and the co-author dropped:\n%s", got)
	}
}

func TestSignedCommitMessageDropsToolSignoffBesideARealOne(t *testing.T) {
	logs := captureDefaultLog(t)
	headline, body := signedCommitMessage([]*gh.RepositoryCommit{
		commitWithSHA("ddd444", "fix: a\n\nWhy.\n\n"+testToolSignoff+"\n"+testHumanSignoff),
	})
	if headline != "fix: a" || strings.Contains(body, "anthropic.com") || !strings.Contains(body, "Claude Dupont") {
		t.Fatalf("headline %q, body:\n%s", headline, body)
	}
	if !strings.Contains(logs.String(), `surface="signed commit" commit=ddd444`) {
		t.Fatalf("log does not name the commit:\n%s", logs.String())
	}
}

// A commit whose only trailer credits a tool, with no sign-off beside it: the
// message hive composes still loses the line (hivecommons/hive#28004).
func TestComposedMessageDropsALoneToolCredit(t *testing.T) {
	for _, line := range []string{"Assisted-by: Claude", "Generated-by: Codex CLI", "Made with [Cursor](https://cursor.com)"} {
		rc := commitWithSHA("eee555", "fix: one\n\nWhy.\n\n"+line)
		if got := commitMessageWithoutAITrailers(rc, false, "squash message"); got != "fix: one\n\nWhy." {
			t.Errorf("%q stayed in the composed message: %q", line, got)
		}
	}
}
