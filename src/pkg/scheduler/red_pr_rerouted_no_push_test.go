package scheduler

import (
	"strings"
	"testing"
)

// hivecommons/hive#20677: a red PR whose owner cannot push is listed for the
// push-capable fixer it was rerouted to, and never for the owner.
func TestFormatRedPRFixData_ReroutedFromNoPushOwner(t *testing.T) {
	data := `{"ci_failing":[
	  {"number":2461,"repo":"acme/saiku","title":"acceptance wording","agent":"quality",
	   "failing_checks":["test"],"rerouted_from":"scanner"}
	]}`
	out := formatRedPRFixData([]byte(data), "quality")
	for _, want := range []string{"#2461 acme/saiku", reroutedNoPushNote("scanner")} {
		if !strings.Contains(out, want) {
			t.Errorf("rerouted fix block missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "paused/unavailable lane") {
		t.Errorf("a no-push reroute must not be worded as a paused lane:\n%s", out)
	}
	if got := formatRedPRFixData([]byte(data), "scanner"); strings.Contains(got, "#2461") {
		t.Errorf("the push-blocked owner must not be listed for the rework:\n%s", got)
	}
}
