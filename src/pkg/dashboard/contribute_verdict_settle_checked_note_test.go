package dashboard

import (
	"context"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// A contributor's "already done" report can cite a merged PR that the hive
// then checks and refuses (seen: a PR whose body says it leaves the issue
// open). The note the hive posts must name what it checked and why it refused
// it, so a maintainer does not have to read the hive log to learn it.
func TestVerdictSettleGH_UnverifiedAlreadyDoneNoteNamesWhatWasChecked(t *testing.T) {
	fx := &settleGHFixture{}
	hub, s := settleGHHub(t, fx)
	s.deps.RecordIssueClaim = (&settleFixture{}).record
	hub.settleVerifier = func(context.Context, string, int, ghpkg.SettlingRef, time.Time) (ghpkg.SettleVerification, error) {
		return ghpkg.SettleVerification{Reason: "PR #41 explicitly leaves issue #7 open"}, nil
	}

	got := hub.settleIssueFromVerdictWithEvidence("o/r", 7, "already fixed by merged PR #41", verdictReasonKindAlreadyDone, &VerdictEvidence{PR: 41}, time.Now(), "kylerankin")
	if got != verdictDispositionAlreadyDoneUnverified {
		t.Fatalf("disposition = %q, want unverified", got)
	}
	fx.mu.Lock()
	if len(fx.comments) != 1 {
		fx.mu.Unlock()
		t.Fatalf("comments = %v, want exactly one", fx.comments)
	}
	body := fx.comments[0]
	fx.comments = nil
	fx.mu.Unlock()
	if !strings.Contains(body, "The hive checked what the report cited and did not accept it as proof: `o/r#41: PR #41 explicitly leaves issue #7 open`. ") {
		t.Errorf("the note does not name the reference the hive checked and why it refused it")
		t.Logf("note: %s", body)
	}
	if !strings.Contains(body, "cited no PR or commit the hive could verify") || !strings.Contains(body, "a maintainer should confirm whether work remains.") {
		t.Errorf("the note lost its existing sentences: %s", body)
	}

	// Nothing cited: the note stays exactly as it was.
	got = hub.settleIssueFromVerdictWithEvidence("o/r", 7, "the e2e fake already handles this", verdictReasonKindAlreadyDone, nil, time.Now(), "kylerankin")
	if got != verdictDispositionAlreadyDoneUnverified {
		t.Fatalf("no reference: disposition = %q, want unverified", got)
	}
	fx.mu.Lock()
	defer fx.mu.Unlock()
	if len(fx.comments) != 1 {
		t.Fatalf("no reference: comments = %v, want exactly one", fx.comments)
	}
	if strings.Contains(fx.comments[0], "The hive checked") {
		t.Errorf("no reference was cited, so the note must not say the hive checked one: %s", fx.comments[0])
	}

	// The helper names at most three references, each in a code span so
	// GitHub links nothing in it, with any backtick replaced.
	if got := alreadyDoneCheckedText(nil); got != "" {
		t.Errorf("nothing refused: got %q, want empty", got)
	}
	gotText := alreadyDoneCheckedText([]string{"o/r#1: a `b` c", "o/r#2: d", "o/r#3: e", "o/r#4: f"})
	wantText := "`o/r#1: a 'b' c`; `o/r#2: d`; `o/r#3: e`"
	if gotText != wantText {
		t.Errorf("checked text = %q, want %q", gotText, wantText)
	}
}
