package ailogin

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
)

// `claude auth login` does two things at once: it prints a link whose page
// shows a code, and it opens its own page, which answers on localhost. When
// the second page is approved, claude signs in and exits without a code. The
// code reader in these tests therefore never answers, and the deadline only
// ends a Run that did not notice the exit.
const childEndsDeadline = 10 * time.Second

// TestRunEndsWhenClaudeSignsInWithoutACode: the child finished the sign-in by
// itself, so Run must return its result instead of waiting for a code.
func TestRunEndsWhenClaudeSignsInWithoutACode(t *testing.T) {
	login, _ := writeFakeCLIScript(t, `#!/bin/sh
printf 'https://claude.ai/oauth/authorize?z-own\n'
printf 'Paste code here if prompted > '
dir=$(dirname "$0")
printf '{"claudeAiOauth":{"accessToken":"a","expiresAt":1700000600000}}' > "$dir/credentials.json"
printf '{"oauthAccount":{"emailAddress":"user@example.com"}}' > "$dir/claude.json"
exit 0
`)
	unblock := make(chan struct{})
	defer close(unblock)
	ctx, cancel := context.WithTimeout(context.Background(), childEndsDeadline)
	defer cancel()

	var stream collectEvents
	result, err := login.Run(ctx, blockingReader{unblock: unblock}, stream.emit)
	if err != nil {
		t.Fatalf("Run() after claude signed in without a code = %v, want no error (stream %v)", err, stream.lines)
	}
	if !result.OK || result.Account != "user@example.com" {
		t.Errorf("result = %+v, want OK with account user@example.com", result)
	}
	if len(stream.events) != 2 || stream.events[1].Event != EventNeedCode {
		t.Errorf("stream = %v, want open_url and need_code only", stream.lines)
	}
}

// TestRunEndsWhenClaudeFailsWithoutACode: the child gave up while Run waited
// for the code, so Run must report that failure at once.
func TestRunEndsWhenClaudeFailsWithoutACode(t *testing.T) {
	login, _ := writeFakeCLIScript(t, `#!/bin/sh
printf 'https://claude.ai/oauth/authorize?z-own\n'
printf 'Paste code here if prompted > '
echo "Couldn't log in" >&2
exit 1
`)
	unblock := make(chan struct{})
	defer close(unblock)
	ctx, cancel := context.WithTimeout(context.Background(), childEndsDeadline)
	defer cancel()

	var stream collectEvents
	_, err := login.Run(ctx, blockingReader{unblock: unblock}, stream.emit)
	var loginErr *LoginError
	if !errors.As(err, &loginErr) || loginErr.Summary != "claude auth login did not complete" {
		t.Fatalf("Run() after claude failed without a code = %v, want the did-not-complete LoginError", err)
	}
	if !strings.Contains(loginErr.Detail, "Couldn't log in") {
		t.Errorf("Detail = %q, want claude's own message", loginErr.Detail)
	}
}

// TestRunSucceedsWhenTheCodeArrivesAfterClaudeSignedIn: claude signed in by
// itself and stopped reading just before the pasted code was written to it.
// The write fails, but the login is there. The script closes its stdin before
// it sets the marker, so the write cannot succeed; the background sleep keeps
// its output open, so Run cannot see the exit there before the code arrives.
func TestRunSucceedsWhenTheCodeArrivesAfterClaudeSignedIn(t *testing.T) {
	login, dir := writeFakeCLIScript(t, `#!/bin/sh
exec 0<&-
printf 'https://claude.ai/oauth/authorize?z-own\n'
printf 'Paste code here if prompted > '
dir=$(dirname "$0")
printf '{"claudeAiOauth":{"accessToken":"a","expiresAt":1700000600000}}' > "$dir/credentials.json"
printf '{"oauthAccount":{"emailAddress":"user@example.com"}}' > "$dir/claude.json"
sleep 2 </dev/null 2>/dev/null &
: > "$dir/exiting"
exit 0
`)
	ctx, cancel := context.WithTimeout(context.Background(), childEndsDeadline)
	defer cancel()
	codeIn, codeOut := io.Pipe()
	defer codeIn.Close()

	type outcome struct {
		result ClaudeLoginResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		var stream collectEvents
		result, err := login.Run(ctx, codeIn, stream.emit)
		done <- outcome{result: result, err: err}
	}()
	testutil.Eventually(t, childEndsDeadline, func() bool {
		_, err := os.Stat(filepath.Join(dir, "exiting"))
		return err == nil
	}, "the fake claude never signed in")
	go func() { _, _ = io.WriteString(codeOut, "late-code\n") }()

	got := <-done
	if got.err != nil {
		t.Fatalf("Run() with a code that came after claude signed in = %v, want no error", got.err)
	}
	if !got.result.OK || got.result.Account != "user@example.com" {
		t.Errorf("result = %+v, want OK with account user@example.com", got.result)
	}
}

// TestRunKeepsClaudeFromOpeningItsOwnPage: the client opens the open_url
// link, so claude must not open a second page. It runs $BROWSER to do that.
func TestRunKeepsClaudeFromOpeningItsOwnPage(t *testing.T) {
	t.Setenv("BROWSER", "some-browser")
	login, dir := writeFakeCLIScript(t, `#!/bin/sh
printf '%s' "$BROWSER" > "$(dirname "$0")/browser.txt"
printf 'https://claude.ai/oauth/authorize?z-own\n'
printf 'Paste code here if prompted > '
read code
exit 1
`)
	var stream collectEvents
	if _, err := login.Run(context.Background(), strings.NewReader("any\n"), stream.emit); err == nil {
		t.Fatal("Run() against a claude that exits 1 = nil error, want failure")
	}
	got, err := os.ReadFile(filepath.Join(dir, "browser.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "true" {
		t.Errorf("claude was started with BROWSER=%q, want \"true\", which opens nothing", got)
	}
}
