package blocker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ghWrapperBlockerKind runs the real _blocker_kind function of
// bin/gh-wrapper.sh on text and returns the kind it prints, "" for none.
func ghWrapperBlockerKind(t *testing.T, text string) string {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "bin", "gh-wrapper.sh"))
	if err != nil {
		t.Fatalf("read gh-wrapper.sh: %v", err)
	}
	_, rest, ok := strings.Cut(string(src), "\n_blocker_kind() {\n")
	if !ok {
		t.Fatal("bin/gh-wrapper.sh has no _blocker_kind function")
	}
	body, _, ok := strings.Cut(rest, "\n}\n")
	if !ok {
		t.Fatal("_blocker_kind has no closing brace at the start of a line")
	}
	script := "_blocker_kind() {\n" + body + "\n}\n_blocker_kind \"$1\" || true\n"
	out, err := exec.Command("bash", "-c", script, "blocker-kind", text).CombinedOutput()
	if err != nil {
		t.Fatalf("_blocker_kind: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// The incident of hivecommons/hive#26684: the wrapper stamped
// "a person must sign the CLA" on comments that never mention a CLA, because
// its pattern matched inside words. The last case is the wrapper's copy of
// hivecommons/hive#25426. Infer already answers "none" for all of them.
func TestGhWrapperBlockerKindIgnoresLookalikes(t *testing.T) {
	for _, text := range []string{
		"no held / draft / `needs-human` member. Both members are human-authored (the signal's author kind `clanker`, work opened on persons' credentials).",
		"What still needs a person: 042a512c was authored and signed off as `Claude <noreply@anthropic.com>`, a bot identity.",
		"stays red while `needs-human` is on the PR, with only the bot line `Signed-off-by: Claude <noreply@anthropic.com>`",
		"needs-human: the App cannot push to the contributor's fork",
	} {
		if k, ok := Infer(text); ok {
			t.Errorf("Infer(%q) = %q; want none", text, k)
		}
		if got := ghWrapperBlockerKind(t, text); got != "" {
			t.Errorf("gh-wrapper _blocker_kind = %q; want none for %q", got, text)
		}
	}
}

// The reports the marker exists for still get it.
func TestGhWrapperBlockerKindStillMarksRealBlockers(t *testing.T) {
	for text, want := range map[string]Kind{
		"needs-human: the contributor must sign the CLA first":                      HumanOnlyCLA,
		"needs-human: sign CLA":                                                     HumanOnlyCLA,
		"The commit is not signed; a person must sign our (CLA).":                   HumanOnlyCLA,
		"a person must sign the contributor license agreement":                      HumanOnlyCLA,
		"needs-human: the App cannot push to the upstream repository":               CapabilityRepoWrite,
		"needs-human: this App lacks the contents: write permission":                CapabilityRepoWrite,
		"needs-human: the App token cannot push workflow files in this repository.": CapabilityWorkflowsPermission,
	} {
		if got := ghWrapperBlockerKind(t, text); got != string(want) {
			t.Errorf("gh-wrapper _blocker_kind(%q) = %q; want %q", text, got, want)
		}
	}
}
