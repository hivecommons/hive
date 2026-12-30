package dashboard

import (
	"os/exec"
	"testing"
)

// TestDialogWords runs dialog_words.test.js: a dialog button
// says what pressing it does, never OK.
func TestDialogWords(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH: the dialog word checks were NOT executed by this run")
	}
	if out, err := exec.Command(node, "--test", "dialog_words.test.js").CombinedOutput(); err != nil {
		t.Fatalf("dialog words suite failed: %v\n%s", err, out)
	}
}
