package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

func noticeRequest(method, path, body, user, role string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if user != "" {
		r.Header.Set("X-Hive-User", user)
	}
	r.Header.Set("X-Hive-Role", role)
	if role == "owner" {
		r.Header.Set(ownerRoleVerifiedHeader, "true")
	}
	return r
}

// A dismissed description reminder stays dismissed for that person on a new
// server reading the same file (a restart) and from any browser, for nobody
// else, and never on the status every viewer shares (hivecommons/hive#28175).
func TestDescriptionReminderDismissalPersistsPerViewer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notices.json")
	start := func() *Server {
		s := newTestServer()
		s.deps = &Dependencies{Config: &config.Config{}}
		s.noticeStoreInst = newStarStore(path)
		s.status = &StatusPayload{Onboarding: &OnboardingStatus{Done: true, DescriptionMissing: true, PublicHive: true}}
		return s
	}
	dismissed := func(s *Server, user, role string) bool {
		t.Helper()
		w := httptest.NewRecorder()
		s.handleOnboardingStatus(w, noticeRequest(http.MethodGet, "/api/onboarding/status", "", user, role))
		var got OnboardingStatus
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || !got.DescriptionMissing {
			t.Fatalf("status = %d %s", w.Code, w.Body.String())
		}
		return got.DescriptionReminderDismissed
	}
	dismiss := func(s *Server, user, role string) int {
		w := httptest.NewRecorder()
		s.handleBannerDismissed(w, noticeRequest(http.MethodPost, "/api/banner-dismissed", `{"id":"hive-description"}`, user, role))
		return w.Code
	}

	s := start()
	if dismissed(s, "ann", "owner") {
		t.Fatal("dismissed before anybody did")
	}
	if code := dismiss(s, "Ann", "owner"); code != http.StatusOK {
		t.Fatalf("dismiss = %d", code)
	}
	if !dismissed(s, "ann", "owner") || dismissed(s, "ben", "owner") {
		t.Fatal("a dismissal is the viewer's own")
	}
	if s.status.Onboarding.DescriptionReminderDismissed {
		t.Fatal("one viewer's dismissal reached the status every viewer shares")
	}
	restarted := start()
	if !dismissed(restarted, "ann", "owner") {
		t.Fatal("the dismissal did not survive a restart")
	}
	// A hive opened with its token alone has no logins: its owner still counts.
	if code := dismiss(restarted, "", "owner"); code != http.StatusOK || !dismissed(restarted, "", "owner") || dismissed(restarted, "ben", "owner") {
		t.Fatalf("token owner: dismiss = %d", code)
	}
	if code := dismiss(restarted, "cat", "read"); code != http.StatusForbidden {
		t.Fatalf("read-only dismiss = %d, want 403", code)
	}
}

// A dismissal that cannot be stored is an error, not a silent success.
func TestDescriptionReminderDismissalFailureIsSaid(t *testing.T) {
	s := newTestServer()
	s.noticeStoreInst = newStarStore(filepath.Join("/dev/null", "notices.json"))
	w := httptest.NewRecorder()
	s.handleBannerDismissed(w, noticeRequest(http.MethodPost, "/api/banner-dismissed", `{"id":"hive-description"}`, "ann", "owner"))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("dismiss = %d, want 500", w.Code)
	}
}
