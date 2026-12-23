package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// TestOpsCardFoldBehaviour runs contribute_ops_card_fold.test.js: every
// Operations card without its own toggle gets a fold button, and folded card
// ids persist in hive.ops.folded.
func TestOpsCardFoldBehaviour(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH - Operations card fold behaviour not executed")
	}
	if out, err := exec.Command(node, "--test", "contribute_ops_card_fold.test.js").CombinedOutput(); err != nil {
		t.Fatalf("Operations card fold suite failed: %v\n%s", err, out)
	}
}

// TestOpsCardFoldStaticWiring pins the key, CSS and init call for card folding.
func TestOpsCardFoldStaticWiring(t *testing.T) {
	body := renderContributePage(t)
	for _, want := range []string{
		`var OPS_FOLD_KEY='hive.ops.folded';`,
		`var opsCardFoldingInit=false;`,
		`.ops-card.ops-card-folded>:not(.ops-card-head){display:none!important}`,
		`function initOpsCardFolding()`,
		`try{initOpsCardFolding();}catch(e){console.error('initOpsCardFolding failed',e);}`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing Operations card fold wiring %q", want)
		}
	}
}
