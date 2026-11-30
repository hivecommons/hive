package github

import (
	"strings"
	"testing"
)

// strayBrand is the name of a different project that Hive's user-facing copy
// once carried by mistake (#20612). Hive is a Hive Commons project.
const strayBrand = "kubestellar"

// TestAppAuthDiagnosisMessageNamesHiveApp locks the not-installed banner copy
// to the Hive GitHub App name, never the stray KubeStellar branding (#20612).
func TestAppAuthDiagnosisMessageNamesHiveApp(t *testing.T) {
	all := []AppAuthState{
		AppStateUnknown, AppStateOK, AppStateNotInstalled, AppStateWrongInstallation,
		AppStateInsufficientPerms, AppStateKeyMissing, AppStateKeyInvalid,
		AppStateNoAppAssigned, AppStateWriteForbidden, AppStateRepoNotCovered,
		AppStateRepoMoved,
	}
	for _, s := range all {
		msg := AppAuthDiagnosis{State: s, ExpectedAccount: "acme"}.Message()
		if strings.Contains(strings.ToLower(msg), strayBrand) {
			t.Errorf("state %s message carries stray branding: %q", s, msg)
		}
	}
	msg := AppAuthDiagnosis{State: AppStateNotInstalled, ExpectedAccount: "acme"}.Message()
	if !strings.Contains(msg, "The Hive GitHub App is not installed on acme") {
		t.Errorf("not-installed message = %q, want it to name the Hive GitHub App", msg)
	}
}
