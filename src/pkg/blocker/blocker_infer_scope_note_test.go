package blocker

import (
	"testing"
	"time"
)

// A person's scope note ("start read-only, no write permission"), a
// "/hive decision" command and a repository path ("hivecommons/hive"), and a
// contributor's own missing access say nothing about what the App can do.
func TestScopeNoteIsNotAMissingAppPermission(t *testing.T) {
	at := time.Date(2026, 11, 25, 11, 36, 39, 0, time.UTC)
	for _, text := range []string{
		"Each PR follows that repo's own review rules. Start read-only (preview, no write permission, no secrets), as the issue says.",
		"One PR per repository (site, docs, printer-app), each starting read-only (preview, no write permission, no secrets).",
		"The change is on my fork, as octocat has no push access to this repo.",
		"/hive decision A: start read-only, no write permission",
		"Filed against hivecommons/hive (no write permission yet, read-only for now).",
	} {
		if k, ok := Infer(text); ok {
			t.Errorf("Infer = %q; want none for %q", k, text)
		}
		if got := ghWrapperBlockerKind(t, "needs-human: "+text); got != "" {
			t.Errorf("gh-wrapper _blocker_kind = %q; want none for %q", got, text)
		}
		l := NewLedger("")
		l.Observe("o/r", 7, text, at)
		if b, ok := l.Blocking("o/r", 7); ok {
			t.Errorf("ledger parks the item on %q; want no blocker for %q", b.Kind, text)
		}
	}
}

// A report about the App, its token or the hive is still a blocker.
func TestMissingAppWriteAccessIsStillABlocker(t *testing.T) {
	for _, text := range []string{
		"needs-human: the token has no write access to this repository",
		"needs-human: the hive has no push access here",
		"needs-human: the GitHub App installation is missing the write permission",
	} {
		if k, ok := Infer(text); !ok || k != CapabilityRepoWrite {
			t.Errorf("Infer(%q) = %q, %v; want %q", text, k, ok, CapabilityRepoWrite)
		}
		if got := ghWrapperBlockerKind(t, text); got != string(CapabilityRepoWrite) {
			t.Errorf("gh-wrapper _blocker_kind(%q) = %q; want %q", text, got, CapabilityRepoWrite)
		}
	}
}
