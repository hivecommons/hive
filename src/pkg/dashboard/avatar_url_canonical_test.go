package dashboard

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The dashboard's browser-facing avatar URLs must use the canonical
// avatars.githubusercontent.com form. The historical
// https://github.com/<login>.png answered with a 302 to the avatar CDN — a
// cross-origin redirect Safari and Chrome refuse for image loads ("Origin
// ... is not allowed by Access-Control-Allow-Origin"), which broke every
// contributor avatar, and for a login with no GitHub account (probe or
// synthetic hive identities) it 404ed on every dashboard load. These tests
// pin the server-side builders that bake an avatar URL into an API response.

func TestLeaderboardAvatarURLUsesAvatarCDN(t *testing.T) {
	setupContributeEnv(t)
	seedContributor(t, "alice", 10, 2)
	// A login with no GitHub account behind it (the avatar-fallback case).
	// It must not carry a bot/test segment: the contribution guard quarantines
	// those at route registration, so such a seed would never reach the board.
	seedContributor(t, "phantom-contributor", 5, 0)

	s := NewServer(0, slog.Default())
	s.registerContributeRoutes()
	req := httptest.NewRequest(http.MethodGet, "/api/leaderboard", nil)
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/leaderboard = %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Leaderboard []LeaderboardEntry `json:"leaderboard"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode leaderboard: %v", err)
	}
	if len(resp.Leaderboard) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(resp.Leaderboard))
	}
	for _, e := range resp.Leaderboard {
		want := "https://avatars.githubusercontent.com/" + e.GitHubUsername
		if e.AvatarURL != want {
			t.Errorf("leaderboard entry %s: avatar_url = %q, want %q", e.GitHubUsername, e.AvatarURL, want)
		}
		if strings.HasPrefix(e.AvatarURL, "https://github.com/") {
			t.Errorf("leaderboard entry %s: avatar_url %q still uses the redirecting github.com form", e.GitHubUsername, e.AvatarURL)
		}
	}
}

func TestAvatarForUsernameFallbackUsesAvatarCDN(t *testing.T) {
	p := &ContributorProfile{GitHubUsername: "octocat"}
	if got := avatarForUsername(p); got != "https://avatars.githubusercontent.com/octocat" {
		t.Errorf("avatarForUsername fallback = %q, want canonical avatar CDN URL", got)
	}
	// A stored avatar (GitHub's CDN URL from a profile fill) still wins.
	p.AvatarURL = "https://avatars.githubusercontent.com/u/583231?v=4"
	if got := avatarForUsername(p); got != p.AvatarURL {
		t.Errorf("avatarForUsername with stored avatar = %q, want %q", got, p.AvatarURL)
	}
}

func TestPresenceAvatarUsesAvatarCDN(t *testing.T) {
	s := newTestServer()
	s.markUserEngaged("alice", time.Now())
	s.createUserSession("alice", "owner")

	req := httptest.NewRequest(http.MethodGet, "/api/presence", nil)
	req.Header.Set("X-Hive-User", "alice")
	w := httptest.NewRecorder()
	s.handlePresenceSnapshot(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/presence = %d, want 200", w.Code)
	}
	var body struct {
		Users []struct {
			Username  string `json:"username"`
			AvatarURL string `json:"avatar_url"`
		} `json:"users"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode presence: %v", err)
	}
	if len(body.Users) != 1 || body.Users[0].Username != "alice" {
		t.Fatalf("presence users = %+v, want alice", body.Users)
	}
	if got := body.Users[0].AvatarURL; got != "https://avatars.githubusercontent.com/alice" {
		t.Errorf("presence avatar_url = %q, want canonical avatar CDN URL", got)
	}
}
