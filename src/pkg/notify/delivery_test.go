package notify

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// TestNotifierDeliverySnapshots pins the per-channel outcome tally
// (hivecommons/hive#26056): a failing webhook must be countable, not only
// deduped in the logs, and a later success must clear the failure streak.
func TestNotifierDeliverySnapshots(t *testing.T) {
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failing.Close()
	working := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer working.Close()

	n := New(config.NotificationsConfig{
		Ntfy:  &config.NtfyConfig{Server: failing.URL, Topic: "test"},
		Slack: &config.SlackConfig{Webhook: working.URL},
	}, slog.Default())

	// Two failed ntfy sends build the streak; one accepted slack send must
	// not touch it.
	if out := n.SendTo("ntfy", "", "t", "m", PriorityDefault); out != OutcomeFailed {
		t.Fatalf("ntfy outcome = %q, want failed", out)
	}
	if out := n.SendTo("ntfy", "", "t", "m", PriorityDefault); out != OutcomeFailed {
		t.Fatalf("ntfy outcome = %q, want failed", out)
	}
	if out := n.SendTo("slack", "", "t", "m", PriorityDefault); out != OutcomeSent {
		t.Fatalf("slack outcome = %q, want sent", out)
	}

	snaps := n.DeliverySnapshots()
	if len(snaps) != 2 {
		t.Fatalf("snapshots = %+v, want ntfy and slack", snaps)
	}
	var ntfy, slack ChannelDeliverySnapshot
	for _, s := range snaps {
		switch s.Channel {
		case "ntfy":
			ntfy = s
		case "slack":
			slack = s
		default:
			t.Fatalf("unexpected channel %q", s.Channel)
		}
	}
	if ntfy.Failed != 2 || ntfy.ConsecutiveFailed != 2 || ntfy.Sent != 0 {
		t.Errorf("ntfy tally = %+v, want 2 consecutive failures", ntfy)
	}
	if !ntfy.LastSent.IsZero() {
		t.Errorf("ntfy LastSent = %v, want zero", ntfy.LastSent)
	}
	if slack.Sent != 1 || slack.ConsecutiveFailed != 0 || slack.Failed != 0 {
		t.Errorf("slack tally = %+v, want one clean send", slack)
	}
	if slack.LastSent.IsZero() {
		t.Error("slack LastSent zero after an accepted send")
	}

	// A ntfy success clears its streak.
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer ok.Close()
	n.cfg.Ntfy = &config.NtfyConfig{Server: ok.URL, Topic: "test"}
	if out := n.SendTo("ntfy", "", "t", "m", PriorityDefault); out != OutcomeSent {
		t.Fatalf("ntfy outcome = %q, want sent", out)
	}
	for _, s := range n.DeliverySnapshots() {
		if s.Channel == "ntfy" {
			if s.ConsecutiveFailed != 0 || s.Sent != 1 {
				t.Errorf("ntfy tally after recovery = %+v, want streak cleared", s)
			}
		}
	}
}

// TestNotifierDeliverySnapshotsEmpty pins the zero state: a notifier that
// never sent reports nothing, so the dashboard omits the check entirely.
func TestNotifierDeliverySnapshotsEmpty(t *testing.T) {
	n := New(config.NotificationsConfig{}, slog.Default())
	if snaps := n.DeliverySnapshots(); len(snaps) != 0 {
		t.Errorf("snapshots = %+v, want none", snaps)
	}
}
