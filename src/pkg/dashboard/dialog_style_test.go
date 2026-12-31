package dashboard

import (
	"os/exec"
	"testing"
)

// TestDialogStyle runs dialog_style.test.js: every dialog draws
// its title, close control and type sizes from one recipe.
func TestDialogStyle(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH: the dialog style checks were NOT executed by this run")
	}
	if out, err := exec.Command(node, "--test", "dialog_style.test.js").CombinedOutput(); err != nil {
		t.Fatalf("dialog style suite failed: %v\n%s", err, out)
	}
}
