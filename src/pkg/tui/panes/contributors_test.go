package panes

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/tui/client"
)

func contributorRoster() client.ContributorRoster {
	return client.ContributorRoster{
		Contributors: []client.Contributor{
			{ContributorID: "c-off", GitHubUsername: "dora", TrustTier: "contributor", TasksCompleted: 5},
			{ContributorID: "c-rev", GitHubUsername: "mallory", TrustTier: "revoked"},
			{ContributorID: "c-on", GitHubUsername: "octocat", TrustTier: "trusted", Online: true},
			{
				ContributorID: "c-act", GitHubUsername: "octocat", TrustTier: "newcomer", Online: true, Active: true,
				Sessions: 2, CLIBackend: "claude", Model: "opus",
				CurrentTask: &client.ContributorTask{TaskID: "t-1", Repo: "hivecommons/hive", Number: 7, Title: "Fix it"},
				ActiveTasks: []client.ContributorTask{
					{TaskID: "t-1", Repo: "hivecommons/hive", Number: 7, Title: "Fix it"},
					{TaskID: "t-2", Repo: "hivecommons/hive", Number: 8, Title: "Fix that"},
				},
			},
		},
		Pool: &client.ContributorPool{Online: 2, Active: 1, Registered: 4, PresenceWindow: "15m0s"},
	}
}

func TestContributorsOverlayLoadingState(t *testing.T) {
	o := NewContributorsOverlay()
	if !o.Loading() || o.Loaded() {
		t.Fatalf("new overlay: Loading=%v Loaded=%v, want true/false", o.Loading(), o.Loaded())
	}
	if _, ok := o.Selected(); ok {
		t.Error("Selected() ok while loading, want false")
	}
	if out := o.View(100, 40); !strings.Contains(out, "Loading contributors") {
		t.Errorf("loading view does not say it is loading:\n%s", out)
	}
}

// TestContributorsOverlayEmptyIsNotAnError: a successful empty roster and a
// failed read must render differently.
func TestContributorsOverlayEmptyIsNotAnError(t *testing.T) {
	empty := NewContributorsOverlay().SetRoster(client.ContributorRoster{Contributors: []client.Contributor{}})
	failed := NewContributorsOverlay().SetError(errors.New("connection refused"))

	emptyView := empty.View(100, 40)
	failedView := failed.View(100, 40)
	if !strings.Contains(emptyView, "No contributors registered") {
		t.Errorf("empty view lacks the empty-roster message:\n%s", emptyView)
	}
	if strings.Contains(emptyView, "unavailable") {
		t.Errorf("empty view reads as a failure:\n%s", emptyView)
	}
	if !strings.Contains(failedView, "Contributors unavailable: connection refused") {
		t.Errorf("failed view lacks the error:\n%s", failedView)
	}
	if strings.Contains(failedView, "No contributors registered") {
		t.Errorf("failed view reads as an empty roster:\n%s", failedView)
	}
	if !empty.Loaded() || failed.Loaded() {
		t.Errorf("Loaded: empty=%v failed=%v, want true/false", empty.Loaded(), failed.Loaded())
	}
}

func TestContributorsOverlayForbidden(t *testing.T) {
	o := NewContributorsOverlay().SetError(&client.APIError{StatusCode: http.StatusForbidden, Path: "/api/contributors"})
	if o.Err() != "Contributors unavailable: access denied" {
		t.Errorf("Err() = %q", o.Err())
	}
}

// TestContributorsOverlayOrdersAndKeepsDuplicates: connected first, revoked
// last, and two entries with the same login stay two rows told apart by ID.
func TestContributorsOverlayOrdersAndKeepsDuplicates(t *testing.T) {
	o := NewContributorsOverlay().SetRoster(contributorRoster())
	var ids []string
	for _, c := range o.Rows() {
		ids = append(ids, c.ContributorID)
	}
	if got, want := strings.Join(ids, ","), "c-act,c-on,c-off,c-rev"; got != want {
		t.Errorf("order = %s, want %s", got, want)
	}

	out := o.View(120, 40)
	for _, want := range []string{"@octocat [c-act]", "@octocat [c-on]", "@dora", "active", "online", "offline",
		"hivecommons/hive#7 Fix it (+1)", "4 registered, 2 online, 1 active (presence window 15m0s)"} {
		if !strings.Contains(out, want) {
			t.Errorf("view lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "@dora [") {
		t.Errorf("a unique login was suffixed with its ID:\n%s", out)
	}
}

func TestContributorsOverlayMoveClampsAndDetail(t *testing.T) {
	o := NewContributorsOverlay().SetRoster(contributorRoster())
	o = o.Move(-1)
	if c, _ := o.Selected(); c.ContributorID != "c-act" {
		t.Errorf("Move(-1) at top selected %q, want c-act", c.ContributorID)
	}
	out := o.View(120, 40)
	for _, want := range []string{"claude · opus", "hivecommons/hive#7 Fix it; hivecommons/hive#8 Fix that", "1 of 4"} {
		if !strings.Contains(out, want) {
			t.Errorf("detail lacks %q:\n%s", want, out)
		}
	}
	o = o.Move(10)
	if c, _ := o.Selected(); c.ContributorID != "c-rev" {
		t.Errorf("Move(10) selected %q, want c-rev", c.ContributorID)
	}
}

// TestContributorsOverlayRefreshKeepsSelectionAndRoster: the cursor follows
// the same contributor across a refresh, and a failed refresh keeps the last
// roster on screen under the error.
func TestContributorsOverlayRefreshKeepsSelectionAndRoster(t *testing.T) {
	o := NewContributorsOverlay().SetRoster(contributorRoster()).Move(2) // c-off
	o = o.BeginRefresh()
	if !o.Loading() {
		t.Fatal("BeginRefresh did not mark a read outstanding")
	}
	if !strings.Contains(o.View(120, 40), "refreshing") {
		t.Error("refreshing view does not say so")
	}

	next := contributorRoster()
	next.Contributors = next.Contributors[:1] // only c-off remains
	o = o.SetRoster(next)
	if c, _ := o.Selected(); c.ContributorID != "c-off" {
		t.Errorf("selection after refresh = %q, want c-off", c.ContributorID)
	}

	o = o.BeginRefresh().SetError(errors.New("timeout"))
	out := o.View(120, 40)
	if !strings.Contains(out, "Contributors unavailable: timeout") || !strings.Contains(out, "@dora") {
		t.Errorf("failed refresh should show the error and keep the roster:\n%s", out)
	}
	if !strings.Contains(out, "Showing the last roster read") {
		t.Errorf("failed refresh does not say the roster is stale:\n%s", out)
	}

	o = o.BeginRefresh().SetRoster(next)
	if o.Err() != "" {
		t.Errorf("Err() after a good refresh = %q, want empty", o.Err())
	}
}

func TestContributorsOverlayWindowsLongRosters(t *testing.T) {
	roster := client.ContributorRoster{}
	for i := 0; i < 50; i++ {
		roster.Contributors = append(roster.Contributors, client.Contributor{
			ContributorID: "c-" + string(rune('a'+i%26)) + string(rune('a'+i/26)), GitHubUsername: "user",
		})
	}
	o := NewContributorsOverlay().SetRoster(roster).Move(49)
	out := o.View(100, 30)
	if !strings.Contains(out, "50 of 50") {
		t.Errorf("view lacks position:\n%s", out)
	}
	if got := strings.Count(out, "\n") + 1; got > 30 {
		t.Errorf("view is %d lines, want it to fit a 30-line terminal", got)
	}
}
