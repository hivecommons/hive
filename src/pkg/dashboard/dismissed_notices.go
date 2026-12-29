package dashboard

import (
	"net/http"
)

// Dashboard notices a viewer dismissed for good (hivecommons/hive#28175).
// They are kept by the hive under the viewer's login, not in the browser, so
// a dismissal holds after a restart and in every browser that person uses.
// The store is the per-user one behind the Activity Monitor's stars: one JSON
// file, login to keys.

// dashboardNoticesPath is where dismissed notices persist.
const dashboardNoticesPath = "/data/dashboard-dismissed-notices.json"

// noticeHiveDescription is the owner's "Describe this hive for contributors"
// reminder.
const noticeHiveDescription = "hive-description"

// noticeSharedOwner stands for the owner of a hive opened with its token
// alone, where nobody has a login. A GitHub login never holds a space.
const noticeSharedOwner = "token owner"

func (s *Server) dismissedNotices() *starStore {
	s.noticesOnce.Do(func() {
		if s.noticeStoreInst == nil {
			s.noticeStoreInst = newStarStore(dashboardNoticesPath)
		}
	})
	return s.noticeStoreInst
}

// noticeViewer is whom a dismissal is kept for; "" when the caller is nobody
// the hive can tell apart.
func (s *Server) noticeViewer(r *http.Request) (login, role string) {
	if login, role = s.npsActor(r); login != "" {
		return login, role
	}
	if role = r.Header.Get("X-Hive-Role"); isOwnerRole(role) && r.Header.Get(ownerRoleVerifiedHeader) == "true" {
		return noticeSharedOwner, role
	}
	return "", ""
}

func (s *Server) noticeDismissed(r *http.Request, id string) bool {
	login, _ := s.noticeViewer(r)
	if login == "" {
		return false
	}
	for _, k := range s.dismissedNotices().List(login) {
		if k == id {
			return true
		}
	}
	return false
}

func (s *Server) dismissNotice(w http.ResponseWriter, r *http.Request, id string) {
	login, role := s.noticeViewer(r)
	if login == "" {
		jsonError(w, "you must be signed in to dismiss this banner", http.StatusForbidden)
		return
	}
	if role == "read" {
		jsonError(w, "read-only users cannot dismiss banners", http.StatusForbidden)
		return
	}
	if _, err := s.dismissedNotices().Set(login, id, true); err != nil {
		if s.logger != nil {
			s.logger.Warn("could not save a dismissed notice", "notice", id, "by", login, "error", err)
		}
		jsonError(w, "could not save the dismissal", http.StatusInternalServerError)
		return
	}
	jsonResponse(w, map[string]bool{"ok": true})
}
