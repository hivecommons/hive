package dashboard

import (
	"os/exec"
	"testing"
)

// TestInboxCardDragAndPrivateWatermark pins the item card's two UI
// invariants: only the left-edge grab bar starts a filing drag (the card body
// keeps its normal cursor and click targets), and a locked item is tinted and
// carries an aria-hidden "private" watermark that clears on unlock without a
// reload. The suite reads the generated static/index.html and the CSS
// sources the browser runs.
func TestInboxCardDragAndPrivateWatermark(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — inbox card affordances not executed")
	}
	if out, err := exec.Command(node, "--test", "inbox_card_drag_private.test.js").CombinedOutput(); err != nil {
		t.Fatalf("inbox card drag/private suite failed: %v\n%s", err, out)
	}
}
