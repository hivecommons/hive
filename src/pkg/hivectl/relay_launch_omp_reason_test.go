package hivectl

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// omp-backend.js --stage refuses a sign-in that has ended and says which one
// and what to do. That text has to reach whoever started the relay.
func TestStageOmpFailureCarriesTheHelpersReason(t *testing.T) {
	const reason = "the selected omp sign-in is disabled on this host: anthropic (invalid_grant). Run omp on the host and /login again, then relaunch."
	p, _ := newRelayTestPlan(t, "omp")
	if err := os.MkdirAll(filepath.Join(p.home, ".omp", "agent"), 0o700); err != nil {
		t.Fatal(err)
	}
	failed := errors.New("exit status 1")
	stubRelayRuntimeCommand(t, func([]string) (string, error) { return "ERROR: " + reason + "\n", failed })
	st := newRelayTestStaging(t, p)
	_, err := p.stageOmp(context.Background(), st)
	if err == nil {
		t.Fatal("a refused omp sign-in must stop the launch")
	}
	want := "could not stage " + filepath.Join(p.home, ".omp") + " for the container: " + reason + ": exit status 1"
	if err.Error() != want {
		t.Errorf("err  = %s\nwant = %s", strings.ReplaceAll(err.Error(), "\n", `\n`), want)
	}
	if !errors.Is(err, failed) {
		t.Error("the error must still wrap the helper's own failure")
	}
	if dirExists(st.cliStage) {
		t.Error("a failed omp stage must not leave the credential copy behind")
	}
}
