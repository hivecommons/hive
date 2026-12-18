package dashboard

import (
	"errors"
	"net/http"

	"github.com/hivecommons/hive/pkg/config"
)

// Operator PR notification and follow APIs (hivecommons/hive#25216).
//
// The routes split cleanly by whose settings they touch:
//
//   - notifications.pr_events is hive-wide and owner-only, like the governor
//     settings handlers it mirrors;
//   - pr-prefs is the caller's own per-event settings, for read-write and
//     above;
//   - pr-follow is the caller's own watch list: any reader may list it, and
//     read-write and above may change it.
//
// Every identity comes from requestUser and every body is validated by the
// shared PRNotificationService, so a caller can only ever address their own
// record. The store the service writes is the same one the delivery engine
// reads, so a save takes effect on the next settle flush.

// requirePRNotificationsRole answers 403 unless the caller holds tier or
// above. It is the read-write gate the preference and follow writes share.
func requirePRNotificationsRole(w http.ResponseWriter, r *http.Request, tier string) bool {
	if !config.RoleAtLeast(r.Header.Get("X-Hive-Role"), tier) {
		jsonError(w, "insufficient access", http.StatusForbidden)
		return false
	}
	return true
}

// prNotificationsError writes the shared validation answer: a missing store
// is a 503 (the feature is not wired in this process), everything else is a
// 400 (the caller's body or target is wrong).
func prNotificationsError(w http.ResponseWriter, err error) {
	if errors.Is(err, errPRNotificationStoreUnavailable) {
		jsonError(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	jsonError(w, err.Error(), http.StatusBadRequest)
}

// GET /api/notifications/pr-events
func (s *Server) handlePRNotificationEventsGet(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	jsonResponse(w, s.prNotificationService().PREventsPayload())
}

// PUT /api/notifications/pr-events
func (s *Server) handlePRNotificationEventsPut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	var body prEventsBody
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	svc := s.prNotificationService()
	if err := svc.ApplyPREvents(body); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	// The managed dashboard-notify-pr-* hooks are derived from the switch, so
	// a save that only enabled or disabled the feature must still re-sync
	// them (#25215).
	syncNotificationHooks(s.deps.Config)
	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after PR events update", "error", err)
	}
	s.auditFromRequest(r, "config_pr_events", auditDetail("section", "notifications.pr_events"), "")
	s.refreshAndPersist()
	jsonResponse(w, map[string]any{"status": "updated", "prEvents": svc.PREventsPayload()})
}

// GET /api/notifications/pr-prefs
func (s *Server) handlePRNotificationPrefsGet(w http.ResponseWriter, r *http.Request) {
	if !requirePRNotificationsRole(w, r, config.RoleReadWrite) {
		return
	}
	payload, err := s.prNotificationService().PrefsPayload(requestUser(r))
	if err != nil {
		prNotificationsError(w, err)
		return
	}
	jsonResponse(w, payload)
}

// PUT /api/notifications/pr-prefs
func (s *Server) handlePRNotificationPrefsPut(w http.ResponseWriter, r *http.Request) {
	if !requirePRNotificationsRole(w, r, config.RoleReadWrite) {
		return
	}
	var body prPrefsBody
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	user := requestUser(r)
	svc := s.prNotificationService()
	if err := svc.SetPrefs(user, body); err != nil {
		prNotificationsError(w, err)
		return
	}
	s.auditFromRequest(r, "config_pr_prefs", auditDetail("section", "notifications.pr_prefs"), "")
	payload, err := svc.PrefsPayload(user)
	if err != nil {
		prNotificationsError(w, err)
		return
	}
	jsonResponse(w, map[string]any{"status": "updated", "prefs": payload})
}

// GET /api/pr-follow
func (s *Server) handlePRFollowGet(w http.ResponseWriter, r *http.Request) {
	if !requirePRNotificationsRole(w, r, config.RoleRead) {
		return
	}
	payload, err := s.prNotificationService().WatchesPayload(requestUser(r))
	if err != nil {
		prNotificationsError(w, err)
		return
	}
	jsonResponse(w, payload)
}

// POST /api/pr-follow
func (s *Server) handlePRFollowPost(w http.ResponseWriter, r *http.Request) {
	if !requirePRNotificationsRole(w, r, config.RoleReadWrite) {
		return
	}
	var body prFollowBody
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	res, err := s.prNotificationService().SetFollow(requestUser(r), body)
	if err != nil {
		prNotificationsError(w, err)
		return
	}
	status := rowActionUnwatched
	if res.Watching {
		status = rowActionWatched
	}
	// result is the shared row-action shape the Activity monitor's toast
	// renders; status stays for clients that predate it (#25219).
	jsonResponse(w, map[string]any{
		"status":   status,
		"watching": res.Watching,
		"pr":       res.PR,
		"repo":     res.Repo,
		"number":   res.Number,
		"result":   rowActionFollowResult(res),
	})
}
