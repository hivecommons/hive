package dashboard

import (
	"context"
	"strings"
	"testing"
)

// A `/hive decision reroute` on a hive with no contributor hub changes
// nothing and says so (hivecommons/hive#23077).
func TestRerouteFromDecisionWithoutHub(t *testing.T) {
	got := (&Server{}).RerouteFromDecision(context.Background(), "acme/widget", 7, "octo", "")
	if !strings.HasPrefix(got, "Not rerouted: ") || !strings.Contains(got, RerouteNoneOnlineReason) || !strings.Contains(got, "Nothing changed") {
		t.Fatalf("reply = %q", got)
	}
	var nilServer *Server
	if got := nilServer.RerouteFromDecision(context.Background(), "acme/widget", 7, "octo", ""); !strings.Contains(got, "nothing changed") {
		t.Fatalf("nil server reply = %q", got)
	}
}
