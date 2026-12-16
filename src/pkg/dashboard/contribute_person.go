package dashboard

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
)

// NoPRVerdictSplit is how one contributor's completed runs that shipped no
// verified PR divide by verdict (#24414). The old single "N shipped no PR"
// figure counted runs that correctly found nothing to do, or asked a person,
// as failures (#24302); this is the split #24353 gave the model rankings, read
// per contributor.
type NoPRVerdictSplit struct {
	// NoWorkNeeded: the run found the issue already done or nothing to change.
	NoWorkNeeded int `json:"no_work_needed"`
	// AskedPerson: the run stopped for a person (needs-decision, blocked or
	// naming another branch). Not the contributor's fault either.
	AskedPerson int `json:"asked_person"`
	// GaveUp: the run ended with no PR and no reason that clears it.
	GaveUp int `json:"gave_up"`
}

// total is the number of runs the split classified.
func (s NoPRVerdictSplit) total() int { return s.NoWorkNeeded + s.AskedPerson + s.GaveUp }

// readNoPRVerdictSplit classifies username's completed no-PR runs in the
// retained run log with effectiveNoPRRunClass, the classifier the model
// rankings use. Evidence-less completions are skipped, as they are in the
// "issues worked" count. ok is false when the log is unreadable or holds no such
// run, so a caller falls back to the plain remainder rather than showing zeros.
func readNoPRVerdictSplit(path, username string) (NoPRVerdictSplit, bool) {
	var split NoPRVerdictSplit
	want := strings.ToLower(strings.TrimSpace(username))
	if want == "" {
		return split, false
	}
	taskRunMu.Lock()
	data, err := os.ReadFile(path)
	taskRunMu.Unlock()
	if err != nil {
		return split, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec TaskRunRecord
		if json.Unmarshal([]byte(line), &rec) != nil {
			continue
		}
		if rec.Outcome != outcomeCompleted || strings.ToLower(rec.Username) != want {
			continue
		}
		if rec.PRVerified && rec.PRURL != "" {
			continue
		}
		if isEvidenceLessCompletion(rec.PRURL, rec.Verdict, rec.CompletionSignal) {
			continue
		}
		switch effectiveNoPRRunClass(rec) {
		case noPRRunNoWorkNeeded:
			split.NoWorkNeeded++
		case noPRRunNeedsDecision, noPRRunBlocked, noPRRunWrongBase:
			split.AskedPerson++
		default:
			split.GaveUp++
		}
	}
	return split, split.total() > 0
}

// handleContributeContributor serves GET /api/contribute/contributor?username=:
// the figures "Your contribution" shows, for any one login, for the person
// panel (#24414). Same builder as /me, so the numbers match what that person
// sees. This route is public (/api/contribute* is a public prefix), so the
// viewer-private fields of /me are dropped: the dismissed announcement id and
// eligible_for_trusted, which the panel never shows. The remaining counters
// are per-login figures this endpoint now serves anonymously; pane output
// stays gated on the runs endpoint.
func (s *Server) handleContributeContributor(w http.ResponseWriter, r *http.Request) {
	username := strings.TrimPrefix(strings.TrimSpace(r.URL.Query().Get("username")), "@")
	if username == "" {
		jsonError(w, "username is required", http.StatusBadRequest)
		return
	}
	profile := findContributor(username)
	// findContributor also resolves a contributor_id; this endpoint is public,
	// so only a GitHub login may name a person here.
	if profile != nil && !strings.EqualFold(profile.GitHubUsername, username) {
		profile = nil
	}
	if profile == nil {
		jsonResponse(w, map[string]any{"github_username": username, "has_profile": false})
		return
	}
	resp := s.contributorSummary(profile, username)
	delete(resp, "announcement_dismissed_id")
	delete(resp, "eligible_for_trusted")
	jsonResponse(w, resp)
}
