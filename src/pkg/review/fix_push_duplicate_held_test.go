package review

import "testing"

// hivecommons/hive#29023: no fix is dispatched to a PR held as a duplicate.
func TestFixPushAllowedDuplicateHeld(t *testing.T) {
	opts := otherBotOpts()
	pr := dispatchPR("sha1")
	if !fixPushAllowed(pr, opts) {
		t.Fatal("the control PR must take a fix")
	}
	pr.DuplicateHeldBy = 28979
	if fixPushAllowed(pr, opts) {
		t.Fatal("a held duplicate took a fix")
	}
}
