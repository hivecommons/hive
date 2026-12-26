package dashboard

import (
	"strings"
	"testing"
)

// `just contribute-list` lists every running relay without a name to give.
func TestContributeListRunsRelayList(t *testing.T) {
	want := "\ncontribute-list:\n    @./bin/hivectl-bootstrap.sh relay list\n"
	if !strings.Contains(justfileSource(t), want) {
		t.Fatalf("the Justfile has no recipe %q", want)
	}
}
