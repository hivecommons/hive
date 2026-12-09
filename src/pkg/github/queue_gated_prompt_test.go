package github

import (
	"strings"
	"testing"
)

func TestQueueGatedBase_NoCheckInstalledIsUngated(t *testing.T) {
	restore := SetQueueGatedBaseCheck(nil)
	defer restore()
	if QueueGatedBaseCheckInstalled() {
		t.Fatal("no check installed, but QueueGatedBaseCheckInstalled is true")
	}
	if QueueGatedBase("o/r", "main") {
		t.Fatal("with no check installed every base must read as not gated")
	}
}

func TestQueueGatedBase_UsesInstalledCheck(t *testing.T) {
	restore := SetQueueGatedBaseCheck(func(repo, base string) bool {
		return repo == "o/r" && base == "main"
	})
	defer restore()
	if !QueueGatedBase("o/r", "main") {
		t.Fatal("o/r main is gated by the installed check")
	}
	if QueueGatedBase("o/r", "v6") {
		t.Fatal("o/r v6 is not gated")
	}
	if QueueGatedBase("o/r", " ") {
		t.Fatal("an empty base is never gated")
	}
}

func TestQueueGatedBaseSyncNote_NamesTheBase(t *testing.T) {
	got := QueueGatedBaseSyncNote("v6")
	want := "the merge queue re-tests against v6; do not merge or rebase v6 unless the PR conflicts or the failure is already fixed on v6"
	if got != want {
		t.Fatalf("note = %q, want %q", got, want)
	}
	if !strings.Contains(QueueGatedBaseSyncNote(""), "re-tests against the base branch") {
		t.Fatal("an unknown base falls back to \"the base branch\"")
	}
}
