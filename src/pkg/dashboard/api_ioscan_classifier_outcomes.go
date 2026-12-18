package dashboard

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

const (
	// ioscanClassifierAuditAction is the audit action the scheduler writes for
	// every input classifier outcome (pkg/scheduler/ioscan_enforce.go).
	ioscanClassifierAuditAction = "ioscan_classifier"
	// ioscanClassifierOutcomesDefaultHours is the trailing window when ?hours
	// is absent.
	ioscanClassifierOutcomesDefaultHours = 24
	// ioscanClassifierOutcomesMaxHours caps the window at the audit log's own
	// retention, so a partial window is never reported as complete.
	ioscanClassifierOutcomesMaxHours = auditMaxAgeDays * 24
	// ioscanClassifierCauseUnrecorded names a failed call whose audit entry
	// predates the error= field (#20763).
	ioscanClassifierCauseUnrecorded = "unrecorded"
)

// ioscanClassifierOutcomesAuditPath is where the counts scan the on-disk
// audit log; "" means the production auditLogPath. Test seam, as
// watchdogActivityAuditPath.
var ioscanClassifierOutcomesAuditPath = ""

// IoscanClassifierOutcomes is the GET /api/ioscan/classifier-outcomes
// response: how the input classifier's work came out over a trailing window,
// so the Input Defense card shows how much text was actually scored (#20765).
type IoscanClassifierOutcomes struct {
	// Hours is the trailing window actually applied (after clamping) and
	// Since its start.
	Hours int    `json:"hours"`
	Since string `json:"since"`
	// Total is every ioscan_classifier audit entry in the window.
	Total int `json:"total"`
	// Scored counts strings the classifier returned a score for, and
	// ScoredByAction splits them by the action taken (allow, warn, redact,
	// block).
	Scored         int            `json:"scored"`
	ScoredByAction map[string]int `json:"scoredByAction"`
	// SkippedCallLimit counts strings left unscored because the per-pass
	// call limit was used up (reason=budget_exhausted), and
	// SkippedCallLimitWithheld the part of it withheld under fail-closed
	// (fail_mode=closed); the rest passed on unscored (#23735).
	SkippedCallLimit         int `json:"skippedCallLimit"`
	SkippedCallLimitWithheld int `json:"skippedCallLimitWithheld"`
	// SkippedDailyQuota counts strings left unscored because the CLI daily
	// quota was reached (reason=daily_quota_exhausted), and
	// SkippedDailyQuotaWithheld the part of it withheld under fail-closed.
	SkippedDailyQuota         int `json:"skippedDailyQuota"`
	SkippedDailyQuotaWithheld int `json:"skippedDailyQuotaWithheld"`
	// Failed counts calls that did not return a score; FailedClosed is the
	// part of it whose text was withheld (reason=error_fail_closed), and
	// FailedByCause splits Failed by the error= cause (timeout, http_<status>,
	// invalid_reply, no_endpoint, pass_stopped, error).
	Failed        int            `json:"failed"`
	FailedClosed  int            `json:"failedClosed"`
	FailedByCause map[string]int `json:"failedByCause"`
	// Other counts entries with a skip reason this readout does not know.
	Other int `json:"other"`
}

func (s *Server) registerIoscanClassifierOutcomeRoutes() {
	s.mux.HandleFunc("GET /api/ioscan/classifier-outcomes", s.handleIoscanClassifierOutcomes)
}

// handleIoscanClassifierOutcomes serves GET
// /api/ioscan/classifier-outcomes?hours=N. Gated like GET /api/audit, since
// every count comes from the audit log.
func (s *Server) handleIoscanClassifierOutcomes(w http.ResponseWriter, r *http.Request) {
	if !config.RoleAtLeast(r.Header.Get("X-Hive-Role"), config.RoleReadWrite) {
		jsonError(w, "insufficient access", http.StatusForbidden)
		return
	}
	hours := ioscanClassifierOutcomesDefaultHours
	if raw := strings.TrimSpace(r.URL.Query().Get("hours")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			jsonError(w, "hours must be a positive integer", http.StatusBadRequest)
			return
		}
		hours = n
	}
	if hours > ioscanClassifierOutcomesMaxHours {
		hours = ioscanClassifierOutcomesMaxHours
	}
	now := time.Now().UTC()
	since := now.Add(-time.Duration(hours) * time.Hour)

	// The file is the record; the ring (500 entries, emptied by a restart)
	// is used only when there is no file at all.
	var entries []AuditEntry
	if s.audit.HasOnDiskLog(ioscanClassifierOutcomesAuditPath) {
		entries = s.audit.ActionsWithPrefixSince(since, ioscanClassifierAuditAction, ioscanClassifierOutcomesAuditPath)
	} else {
		entries = s.audit.RecentWithPrefixSince(since, ioscanClassifierAuditAction)
	}
	jsonResponse(w, buildIoscanClassifierOutcomes(entries, since, hours))
}

// buildIoscanClassifierOutcomes counts the classifier outcomes in entries at
// or after since. Pure, so the handler test and unit tests share it.
func buildIoscanClassifierOutcomes(entries []AuditEntry, since time.Time, hours int) IoscanClassifierOutcomes {
	out := IoscanClassifierOutcomes{
		Hours:          hours,
		Since:          since.UTC().Format(time.RFC3339),
		ScoredByAction: map[string]int{},
		FailedByCause:  map[string]int{},
	}
	for _, e := range entries {
		if e.Action != ioscanClassifierAuditAction {
			continue
		}
		t, err := time.Parse(time.RFC3339, e.Timestamp)
		if err != nil || t.Before(since) {
			continue
		}
		attrs := parseAuditDetailAttrs(e.Detail)
		out.Total++
		action := attrs["action"]
		if action != "skip" {
			out.Scored++
			if action == "" {
				action = "unknown"
			}
			out.ScoredByAction[action]++
			continue
		}
		// Entries written before the fail_mode= field passed on unscored.
		withheld := attrs["fail_mode"] == "closed"
		switch reason := attrs["reason"]; reason {
		case "budget_exhausted":
			out.SkippedCallLimit++
			if withheld {
				out.SkippedCallLimitWithheld++
			}
		case "daily_quota_exhausted":
			out.SkippedDailyQuota++
			if withheld {
				out.SkippedDailyQuotaWithheld++
			}
		case "error", "error_fail_closed":
			out.Failed++
			if reason == "error_fail_closed" {
				out.FailedClosed++
			}
			cause := attrs["error"]
			if cause == "" {
				cause = ioscanClassifierCauseUnrecorded
			}
			out.FailedByCause[cause]++
		default:
			out.Other++
		}
	}
	return out
}
