package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// The dashboard actor note decides who is credited with lifting a hold, and
// anyone who can comment can type its marker.
func TestDashboardHoldReleaseActor(t *testing.T) {
	const appBot = "hive-app[bot]"
	liftedAt := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	release := func(actor string) string {
		return DashboardHoldNoteMarker + "\n- " + dashboardHoldReleasePrefix + "@" + actor + ": `hold` removed"
	}
	note := func(author, body string, created, updated time.Time) *gh.IssueComment {
		cm := &gh.IssueComment{
			User:      &gh.User{Login: gh.Ptr(author)},
			Body:      gh.Ptr(body),
			CreatedAt: &gh.Timestamp{Time: created},
		}
		if !updated.IsZero() {
			cm.UpdatedAt = &gh.Timestamp{Time: updated}
		}
		return cm
	}
	old := liftedAt.Add(-time.Hour)

	tests := []struct {
		name     string
		comments []*gh.IssueComment
		want     string
	}{
		{name: "edited at the removal", comments: []*gh.IssueComment{note(appBot, release("alice"), old, liftedAt)}, want: "alice"},
		{name: "edited at the end of the window", comments: []*gh.IssueComment{note(appBot, release("alice"), old, liftedAt.Add(dashboardHoldNoteWindow))}, want: "alice"},
		{name: "no update stamp falls back to creation", comments: []*gh.IssueComment{note(appBot, release("alice"), liftedAt, time.Time{})}, want: "alice"},
		{name: "forged by another author", comments: []*gh.IssueComment{note("mallory", release("mallory"), liftedAt, liftedAt)}},
		{name: "older release", comments: []*gh.IssueComment{note(appBot, release("alice"), old, liftedAt.Add(-time.Second))}},
		{name: "edited after the window", comments: []*gh.IssueComment{note(appBot, release("alice"), liftedAt, liftedAt.Add(dashboardHoldNoteWindow+time.Second))}},
		{name: "forgery does not shadow the real note", comments: []*gh.IssueComment{
			note("mallory", release("mallory"), liftedAt, liftedAt),
			note(appBot, release("alice"), liftedAt, liftedAt),
		}, want: "alice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(tt.comments)
			}))
			t.Cleanup(srv.Close)
			c := newTestClient(t, srv, "org", []string{"org/repo"})
			c.appBotLogin = appBot

			got, err := c.dashboardHoldReleaseActor(context.Background(), "org", "repo", 7, "hold", liftedAt)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Fatalf("actor = %q, want %q", got, tt.want)
			}
		})
	}
}

// A comment listing that fails must surface, not read as "nobody released it".
func TestDashboardHoldReleaseActorListError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv, "org", []string{"org/repo"})
	c.appBotLogin = "hive-app[bot]"

	if _, err := c.dashboardHoldReleaseActor(context.Background(), "org", "repo", 7, "hold", time.Now()); err == nil {
		t.Fatal("want the listing error, got nil")
	}
}
