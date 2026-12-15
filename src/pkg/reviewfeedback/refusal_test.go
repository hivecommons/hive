package reviewfeedback

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/logscrub"
)

// The stored reason is the reduced one and survives a reload; the note lists
// at most maxListedRefusalReasons distinct reasons, then how many more.
func TestRecordBlockedReply_KeepsReducedReasonAndNoteCapsDistinctReasons(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir)
	now := time.Now()
	key := "o/r#678"
	reasons := []string{
		"review-thread write refused: o/r#678 was opened by agent scanner, not by sec-check. Do NOT retry.",
		"reason two",
		"reason two",
		"reason three",
		"reason four",
		"reason five.",
	}
	for i, r := range reasons {
		if err := s.RecordBlockedReply(key, ReplyDraft{InReplyTo: string(rune('a' + i)), Body: "draft", Reason: r, At: now}); err != nil {
			t.Fatal(err)
		}
	}
	reloaded, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	due := reloaded.BlockedDraftsDue(key, now, time.Hour)
	if len(due) != len(reasons) || due[0].Reason != "o/r#678 was opened by agent scanner, not by sec-check" || due[5].Reason != "reason five" {
		t.Fatalf("stored reasons must be reduced and survive a reload: %+v", due)
	}
	want := "the hive's proxy refused the reply (o/r#678 was opened by agent scanner, not by sec-check; reason two; reason three; 2 more), so it was not posted"
	if got := RefusedReplyReason(due); got != want {
		t.Fatalf("RefusedReplyReason =\n%q\nwant\n%q", got, want)
	}
	if got := RefusedReplyReason([]ReplyDraft{{Body: "draft"}}); got != "the hive's proxy refused the reply, so it was not posted" {
		t.Fatalf("a draft without a reason keeps the original wording, got %q", got)
	}
}

func TestRefusalReason_OneLineNoCredentialsBounded(t *testing.T) {
	cases := []struct{ name, raw, want string }{
		{"empty", "", ""},
		{"whitespace collapsed", "  blocked\n by   mode\tISSUES_ONLY  ", "blocked by mode ISSUES_ONLY"},
		{"url userinfo", `lookup failed (Get "https://user:pw@api.github.com/x": EOF)`, `lookup failed (Get "https://[REDACTED]@api.github.com/x": EOF)`},
		{"query credential", "GET /x?a=1&token=abc123 failed", "GET /x?a=1&token=[REDACTED] failed"},
		{"github token", "token ghp_abcdefghijklmnop0123 rejected", "token [REDACTED] rejected"},
	}
	for _, tc := range cases {
		if got := RefusalReason(tc.raw); got != tc.want {
			t.Errorf("%s: RefusalReason(%q) = %q, want %q", tc.name, tc.raw, got, tc.want)
		}
	}
	long := RefusalReason(strings.Repeat("x", refusalReasonRunes+50))
	if n := len([]rune(long)); n != refusalReasonRunes+len("...") || !strings.HasSuffix(long, "...") {
		t.Errorf("a long reason must be cut to %d runes plus an ellipsis, got %d", refusalReasonRunes, n)
	}
}

// A draft the proxy refused is stored for the needs-human note, so its body
// must never persist a credential the proxy itself would have blocked
// (GHSA-5jfc-9x64-jv63): a credential-guard refusal keeps a placeholder, and
// every other refusal keeps the draft scrubbed, withheld when a shape
// survives the scrub.
func TestRedactReplyBody(t *testing.T) {
	// Assembled at runtime so the literal never resembles a real credential
	// to repository scanners.
	token := "token gh" + "p_abcdefghijklmnopqrstuvwxyz"
	if _, found := logscrub.FindSecret(token); !found {
		t.Fatal("fixture is not credential-shaped")
	}
	if got := RedactReplyBody("plain draft", "review-thread write refused: someone else's PR"); got != "plain draft" {
		t.Fatalf("plain draft changed: %q", got)
	}
	if got := RedactReplyBody("use "+token+" here", "review-thread write refused: someone else's PR"); strings.Contains(got, "p_abcdefghijklmnopqrstuvwxyz") {
		t.Fatalf("credential-bearing draft stored unredacted: %q", got)
	}
	if got := RedactReplyBody("here: "+token, "credential shape in write body: github-token"); got != WithheldReplyBody {
		t.Fatalf("credential-guard refusal must keep the placeholder, got %q", got)
	}
}
