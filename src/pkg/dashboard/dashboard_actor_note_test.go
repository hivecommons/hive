package dashboard

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// TestRepoItemHoldNoteNamesDashboardUserAndIsEditedInPlace: a hold release
// from the dashboard leaves one comment naming the signed-in user (GitHub
// records the Hive App as the label's actor), and the next hold action on
// the same item edits that comment instead of posting another
// (hivecommons/hive#19852).
func TestRepoItemHoldNoteNamesDashboardUserAndIsEditedInPlace(t *testing.T) {
	mock := &repoHoldMock{permission: map[string]string{"writer": "maintain"}, issueLabels: []string{"hold"}}
	srv := newRepoHoldServer(t, mock)

	if w := postRepoHold(t, srv, "writer", false, false); w.Code != http.StatusOK {
		t.Fatalf("release: code=%d body=%s", w.Code, w.Body.String())
	}
	if mock.commentPosts != 1 || mock.commentEdits != 0 {
		t.Fatalf("release: posts=%d edits=%d, want one new comment", mock.commentPosts, mock.commentEdits)
	}
	body := fmt.Sprint(mock.comments[0]["body"])
	if !strings.Contains(body, dashboardActorNoteMarker(dashboardActorKindHold)) ||
		!strings.Contains(body, "Hold released from the Hive dashboard by @writer: `hold` removed") {
		t.Fatalf("release note = %q, want the marker and the dashboard user", body)
	}

	if w := postRepoHold(t, srv, "", true, true); w.Code != http.StatusOK {
		t.Fatalf("owner add: code=%d body=%s", w.Code, w.Body.String())
	}
	if mock.commentPosts != 1 || mock.commentEdits != 1 || len(mock.comments) != 1 {
		t.Fatalf("second click: posts=%d edits=%d comments=%d, want the existing comment edited", mock.commentPosts, mock.commentEdits, len(mock.comments))
	}
	body = fmt.Sprint(mock.comments[0]["body"])
	added := strings.Index(body, "Hold added from the Hive dashboard by the hive owner: `hive-pause/h1` added")
	released := strings.Index(body, "Hold released from the Hive dashboard by @writer")
	if added < 0 || released < 0 || added > released {
		t.Fatalf("edited note = %q, want the add first and the earlier release kept", body)
	}

	off := false
	srv.deps.Config.Dashboard.AttributeLabelActions = &off
	if w := postRepoHold(t, srv, "writer", false, false); w.Code != http.StatusOK {
		t.Fatalf("release with notes off: code=%d body=%s", w.Code, w.Body.String())
	}
	if mock.commentPosts != 1 || mock.commentEdits != 1 {
		t.Fatalf("notes off: posts=%d edits=%d, want no comment write", mock.commentPosts, mock.commentEdits)
	}
	if len(mock.removed) != 2 {
		t.Fatalf("notes off: removed=%v, want the hold still released", mock.removed)
	}
}

// TestApprovalNoteNamesReleasedLabelsOnly: an approval's note lists the
// labels it took off for the person (needs-human, the sentinel label) and
// is skipped when it removed none.
func TestApprovalNoteNamesReleasedLabelsOnly(t *testing.T) {
	mock := &repoHoldMock{}
	srv := newRepoHoldServer(t, mock)
	ctx := context.Background()

	srv.noteApprovalReleased(ctx, "testorg/testrepo", 7, dashboardActor{User: "writer"}, []string{"approval-recorded", "admitted"})
	if mock.commentPosts != 0 {
		t.Fatalf("approval without a released label posted %d comments, want none", mock.commentPosts)
	}
	srv.noteApprovalReleased(ctx, "testorg/testrepo", 7, dashboardActor{User: "writer"}, []string{"approval-recorded", "needs-human"})
	if mock.commentPosts != 1 {
		t.Fatalf("approval lifting needs-human: posts=%d, want 1", mock.commentPosts)
	}
	if body := fmt.Sprint(mock.comments[0]["body"]); !strings.Contains(body, "Approved from the Hive dashboard by @writer: `needs-human` removed") {
		t.Fatalf("approval note = %q, want the user and the lifted label", body)
	}
}

func TestRenderDashboardActorNoteKeepsNewestEntries(t *testing.T) {
	marker := dashboardActorNoteMarker(dashboardActorKindHold)
	at := time.Date(2026, 11, 25, 15, 50, 0, 0, time.UTC)
	body := ""
	for i := range dashboardActorNoteMaxEntries + 3 {
		body = renderDashboardActorNote(marker, body, dashboardActorEntry(fmt.Sprintf("Hold %d", i), dashboardActor{User: "writer"}, "", at))
	}
	if n := strings.Count(body, "\n- "); n != dashboardActorNoteMaxEntries {
		t.Fatalf("entries = %d, want %d:\n%s", n, dashboardActorNoteMaxEntries, body)
	}
	newest := fmt.Sprintf("- Hold %d from the Hive dashboard by @writer (2026-11-25 15:50 UTC).", dashboardActorNoteMaxEntries+2)
	if !strings.HasPrefix(body, marker+"\n") || !strings.Contains(body, newest) || strings.Contains(body, "- Hold 2 ") {
		t.Fatalf("note = %q, want the marker first, the newest entry kept and the oldest dropped", body)
	}
	if got := dashboardActorName("ibmid:5500087VJB"); got != "`ibmid:5500087VJB`" {
		t.Fatalf("hub identity named %q, want it in code without an @-mention", got)
	}
}

// Proven GitHub login in the actor note (hivecommons/hive#20126). An SSO
// session for a non-GitHub identity with an active proven link is named by
// that login as a plain profile link (no @-mention, so nobody is notified of
// their own action); without an active link the identity is named with
// "(no linked GitHub login)". The audit entry keeps the sign-in identity.

const (
	actorNoteProfileLink = "[" + linkGitHub + "](https://github.com/" + linkGitHub + ")"
	actorNoteFallback    = "`" + linkOIDCUser + "` (no linked GitHub login)"
)

// actorNoteSession creates a session for linkOIDCUser, with a proven link to
// login when login is set, and returns its cookie.
func actorNoteSession(t *testing.T, srv *Server, login string) *http.Cookie {
	t.Helper()
	id := srv.createUserSessionWithGitHubLogin(linkOIDCUser, config.RoleOwner, login, time.Now().Add(-time.Hour))
	if id == "" {
		t.Fatal("session not created")
	}
	return &http.Cookie{Name: sessionCookieName, Value: id}
}

// actorNoteRequest is a dashboard request from cookie's session, carrying
// the identity headers the session middleware sets for it.
func actorNoteRequest(method, path, body string, cookie *http.Cookie) *http.Request {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hive-User", linkOIDCUser)
	markOwnerRequest(req)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return req
}

func releaseHoldAs(t *testing.T, srv *Server, mock *repoHoldMock, cookie *http.Cookie) string {
	t.Helper()
	mock.issueLabels = []string{"hold"}
	mock.comments = nil
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, actorNoteRequest(http.MethodPost, "/api/repos/testorg/testrepo/items/7/hold", `{"held":false}`, cookie))
	if w.Code != http.StatusOK {
		t.Fatalf("release: code=%d body=%s", w.Code, w.Body.String())
	}
	if len(mock.comments) != 1 {
		t.Fatalf("release: comments=%d, want one note", len(mock.comments))
	}
	return fmt.Sprint(mock.comments[0]["body"])
}

func TestHoldNoteNamesProvenGitHubLoginAsProfileLink(t *testing.T) {
	mock := &repoHoldMock{}
	srv := newRepoHoldServer(t, mock)
	cookie := actorNoteSession(t, srv, linkGitHub)

	body := releaseHoldAs(t, srv, mock, cookie)
	if !strings.Contains(body, "Hold released from the Hive dashboard by "+actorNoteProfileLink+": `hold` removed") {
		t.Fatalf("note = %q, want the proven login as a profile link", body)
	}
	if strings.Contains(body, linkOIDCUser) || strings.Contains(body, "@"+linkGitHub) {
		t.Fatalf("note = %q, want neither the sign-in identity nor an @-mention", body)
	}
	var audited bool
	for _, e := range srv.audit.Recent(200) {
		if e.Action == "repo_item_hold_remove" {
			audited = true
			if e.User != linkOIDCUser {
				t.Fatalf("audit user = %q, want the sign-in identity %q", e.User, linkOIDCUser)
			}
		}
	}
	if !audited {
		t.Fatal("hold release not audited")
	}
}

func TestHoldNoteFallsBackWithoutActiveGitHubLink(t *testing.T) {
	mock := &repoHoldMock{}
	srv := newRepoHoldServer(t, mock)

	// No link at all.
	if body := releaseHoldAs(t, srv, mock, actorNoteSession(t, srv, "")); !strings.Contains(body, "Hold released from the Hive dashboard by "+actorNoteFallback) {
		t.Fatalf("unlinked note = %q, want the fallback", body)
	}

	// A link past sessionGitHubLinkTTL.
	stale := actorNoteSession(t, srv, linkGitHub)
	srv.sessionMu.Lock()
	srv.userSessions[stale.Value].GitHubLinkSetAt = time.Now().Add(-sessionGitHubLinkTTL - time.Minute)
	srv.sessionMu.Unlock()
	if body := releaseHoldAs(t, srv, mock, stale); !strings.Contains(body, actorNoteFallback) || strings.Contains(body, actorNoteProfileLink) {
		t.Fatalf("stale-link note = %q, want the fallback", body)
	}

	// A link the owner revoked.
	revoked := actorNoteSession(t, srv, linkGitHub)
	if body := releaseHoldAs(t, srv, mock, revoked); !strings.Contains(body, actorNoteProfileLink) {
		t.Fatalf("live-link note = %q, want the profile link before the revoke", body)
	}
	if w := revokeReq(t, srv, `{"identity":"`+linkOIDCUser+`"}`, true); w.Code != http.StatusOK {
		t.Fatalf("revoke = %d %s", w.Code, w.Body.String())
	}
	if body := releaseHoldAs(t, srv, mock, revoked); !strings.Contains(body, actorNoteFallback) || strings.Contains(body, actorNoteProfileLink) {
		t.Fatalf("revoked-link note = %q, want the fallback", body)
	}
}

func TestTriageNoteNamesProvenGitHubLogin(t *testing.T) {
	for _, tc := range []struct {
		name, login, want string
	}{
		{"linked", linkGitHub, "Triage accepted from the Hive dashboard by " + actorNoteProfileLink},
		{"unlinked", "", "Triage accepted from the Hive dashboard by " + actorNoteFallback},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock := &acceptTriageMock{issueLabels: []string{"bug", "needs-triage"}}
			srv := newAcceptTriageServer(t, mock)
			w := httptest.NewRecorder()
			srv.mux.ServeHTTP(w, actorNoteRequest(http.MethodPost, "/api/repos/testorg/testrepo/items/7/accept-triage", `{}`, actorNoteSession(t, srv, tc.login)))
			if w.Code != http.StatusOK {
				t.Fatalf("accept: code=%d body=%s", w.Code, w.Body.String())
			}
			if len(mock.notes) != 1 || !strings.Contains(mock.notes[0], tc.want) {
				t.Fatalf("notes = %q, want one containing %q", mock.notes, tc.want)
			}
		})
	}
}

func TestApprovalNoteNamesProvenGitHubLogin(t *testing.T) {
	for _, tc := range []struct {
		name, login, want string
	}{
		{"linked", linkGitHub, "Approved from the Hive dashboard by " + actorNoteProfileLink + ": `needs-human` removed"},
		{"unlinked", "", "Approved from the Hive dashboard by " + actorNoteFallback + ": `needs-human` removed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock := &repoHoldMock{}
			srv := newRepoHoldServer(t, mock)
			req := actorNoteRequest(http.MethodPost, "/api/repos/testorg/testrepo/items/7/decision", `{}`, actorNoteSession(t, srv, tc.login))
			srv.noteApprovalReleased(context.Background(), "testorg/testrepo", 7, srv.dashboardActorFromRequest(req), []string{"needs-human"})
			if len(mock.comments) != 1 {
				t.Fatalf("approval: comments=%d, want one note", len(mock.comments))
			}
			if body := fmt.Sprint(mock.comments[0]["body"]); !strings.Contains(body, tc.want) {
				t.Fatalf("approval note = %q, want %q", body, tc.want)
			}
		})
	}
}

// A session cookie for another identity than the request's X-Hive-User
// lends that request no GitHub login.
func TestDashboardActorIgnoresSessionOfAnotherIdentity(t *testing.T) {
	srv := newRepoHoldServer(t, &repoHoldMock{})
	req := actorNoteRequest(http.MethodPost, "/", `{}`, actorNoteSession(t, srv, linkGitHub))
	req.Header.Set("X-Hive-User", "custom:someone-else")
	if got := srv.dashboardActorFromRequest(req); got.GitHubLogin != "" || got.name() != "`custom:someone-else` (no linked GitHub login)" {
		t.Fatalf("actor = %+v (%q), want no login for another identity", got, got.name())
	}
}
