package agent

import "testing"

const connectorsWarning = "! Run /login again to use Connectors. Your saved GitHub authorization is missing the write:plugin_gateway_connections permission."

func TestConnectorsPermissionWarningIsNotLoginPrompt(t *testing.T) {
	lines := []string{"Copilot v1.0.118", connectorsWarning, "❯ ", "No escalated PRs awaiting adjudication."}
	if paneShowsLoginPrompt(lines) {
		t.Fatal("optional Connectors warning must not read as a login prompt")
	}
	// NeedsLogin is the only input to the token-restart heal, so false here
	// means the restart budget is never consumed.
	if st := ClassifyAuthPane(lines); st.NeedsLogin {
		t.Fatalf("ClassifyAuthPane = %+v, want NeedsLogin=false", st)
	}
}

func TestConnectorsPermissionWarningDoesNotHideLoginPrompt(t *testing.T) {
	for _, prompt := range []string{
		"Please run /login",
		"Login expired · Please run /login",
		"Run /login again to use Connectors. Please run /login",
		"Run /login again to use Copilot",
	} {
		for _, lines := range [][]string{{prompt}, {connectorsWarning, prompt}, {prompt, connectorsWarning}} {
			if !paneShowsLoginPrompt(lines) {
				t.Errorf("genuine login prompt must still be detected: %q", lines)
			}
			if !ClassifyAuthPane(lines).NeedsLogin {
				t.Errorf("ClassifyAuthPane must report NeedsLogin: %q", lines)
			}
		}
	}
}
