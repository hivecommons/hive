package dashboard

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// reconcileClankerModeEntries records new close/report entry times after a
// settings save that changed a repository's effective action, so the
// "already open" boundary moves with the setting. It is idempotent: Reconcile
// records a new time only when the effective action changed.
func (s *Server) reconcileClankerModeEntries() {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return
	}
	entries := s.ClankerModeEntries()
	if entries == nil {
		return
	}
	cfg := s.deps.Config
	effective := make(map[string]config.ClankerAction, len(cfg.Project.Repos))
	for _, repo := range cfg.Project.Repos {
		qualified := config.QualifyRepo(cfg.Project.Org, repo)
		effective[qualified] = cfg.ClankerRequestedPolicyForRepo(qualified).Action
	}
	entries.Reconcile(effective, time.Now())
}

// Dashboard settings and helpers for the clanker-requested policy
// (hivecommons/hive#23935). The hive-wide fields ride the Labels settings
// save and the per-repository overrides ride the Repos save, both owner-only
// and audited. Two small owner-only endpoints support the editor: resolving a
// login to its GitHub account ID (so an approved account survives a rename),
// and rendering a notice preview without posting it.

// clankerRepoBody is one repository's clanker overrides in the Repos save. A
// nil map value (JSON null) clears every override; within a value a nil
// field inherits, and a present empty tier list means no tier approves here.
type clankerRepoBody struct {
	Action        *string          `json:"action"`
	ApprovedTiers *[]string        `json:"approvedTiers"`
	ApprovedUsers []clankerAccount `json:"approvedUsers"`
	CloseMessage  *string          `json:"closeMessage"`
	ParkMessage   *string          `json:"parkMessage"`
}

type clankerAccount struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
}

// clankerSetting converts one repository body into a config setting, rejecting
// a malformed action, tier set, account entry or over-long notice.
func (b *clankerRepoBody) setting(repo string) (*config.ClankerRepoSetting, bool) {
	if b == nil {
		return nil, true
	}
	s := &config.ClankerRepoSetting{}
	if b.Action != nil {
		action := strings.TrimSpace(*b.Action)
		if action != "" {
			s.Action = &action
		}
	}
	if b.ApprovedTiers != nil {
		tiers := append([]string{}, (*b.ApprovedTiers)...)
		s.ApprovedTiers = &tiers
	}
	for _, a := range b.ApprovedUsers {
		s.ApprovedUsers = append(s.ApprovedUsers, config.ClankerApprovedUser{ID: a.ID, Login: strings.TrimSpace(a.Login)})
	}
	if b.CloseMessage != nil {
		v := *b.CloseMessage
		s.CloseMessage = &v
	}
	if b.ParkMessage != nil {
		v := *b.ParkMessage
		s.ParkMessage = &v
	}
	probe := config.RepoPolicy{
		Repo:                          repo,
		ClankerRequestedAction:        s.Action,
		ClankerRequestedApprovedTiers: s.ApprovedTiers,
		ClankerRequestedApprovedUsers: s.ApprovedUsers,
		ClankerRequestedCloseMessage:  s.CloseMessage,
		ClankerRequestedParkMessage:   s.ParkMessage,
	}
	if err := config.ValidateRepoPolicyClanker(probe); err != nil {
		return nil, false
	}
	return s, true
}

// clankerEffectiveApprovedTiers is the hive-wide approved tier set, defaulted.
func clankerEffectiveApprovedTiers(rt config.ReporterTrustConfig) []string {
	if rt.ClankerRequestedApprovedTiers != nil {
		return append([]string{}, (*rt.ClankerRequestedApprovedTiers)...)
	}
	return append([]string{}, config.DefaultClankerApprovedTiers...)
}

func clankerUsersPayload(users []config.ClankerApprovedUser) []map[string]any {
	out := make([]map[string]any, 0, len(users))
	for _, u := range users {
		out = append(out, map[string]any{"id": u.ID, "login": u.Login})
	}
	return out
}

// clankerIDsPayload renders an ID-keyed approved-account map as a stable list.
func clankerIDsPayload(ids map[int64]string) []map[string]any {
	keys := make([]int64, 0, len(ids))
	for id := range ids {
		keys = append(keys, id)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	out := make([]map[string]any, 0, len(keys))
	for _, id := range keys {
		out = append(out, map[string]any{"id": id, "login": ids[id]})
	}
	return out
}

// repoClankerRequestedPayload reports one repository's effective policy and
// the raw override, so the row shows both the value in force and whether it is
// inherited.
func repoClankerRequestedPayload(cfg *config.Config, repo string) map[string]any {
	p := cfg.ClankerRequestedPolicyForRepo(repo)
	out := map[string]any{
		"effective": map[string]any{
			"action":        p.Action.String(),
			"approvedTiers": nonNilStrings(p.ApprovedTiers),
			"approvedUsers": clankerIDsPayload(p.ApprovedIDs),
			"closeMessage":  p.CloseMessage,
			"parkMessage":   p.ParkMessage,
		},
	}
	if rp, ok := cfg.RepoPolicyFor(repo); ok {
		v := map[string]any{}
		if rp.ClankerRequestedAction != nil {
			v["action"] = strings.TrimSpace(*rp.ClankerRequestedAction)
		}
		if rp.ClankerRequestedApprovedTiers != nil {
			v["approvedTiers"] = append([]string{}, (*rp.ClankerRequestedApprovedTiers)...)
		}
		if len(rp.ClankerRequestedApprovedUsers) > 0 {
			v["approvedUsers"] = clankerUsersPayload(rp.ClankerRequestedApprovedUsers)
		}
		if rp.ClankerRequestedCloseMessage != nil {
			v["closeMessage"] = *rp.ClankerRequestedCloseMessage
		}
		if rp.ClankerRequestedParkMessage != nil {
			v["parkMessage"] = *rp.ClankerRequestedParkMessage
		}
		if len(v) > 0 {
			out["value"] = v
		}
	}
	return out
}

// handleClankerAccountResolve turns a login into its GitHub account ID, owner
// only. An unknown login is refused with 404, so the account list never gains
// an entry that matches nobody.
func (s *Server) handleClankerAccountResolve(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.GHClient == nil {
		jsonError(w, "github client unavailable", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		Login string `json:"login"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	login := strings.TrimSpace(body.Login)
	if login == "" {
		jsonError(w, "login is required", http.StatusBadRequest)
		return
	}
	id, resolved, err := s.deps.GHClient.ResolveGitHubUser(r.Context(), login)
	if err != nil {
		jsonError(w, "unknown GitHub login: "+login, http.StatusNotFound)
		return
	}
	jsonResponse(w, map[string]any{"id": id, "login": resolved})
}

// handleClankerNoticePreview renders a notice exactly as it would be posted,
// with an example linked issue and the relay link, and the addendum after it.
// It posts nothing to GitHub.
func (s *Server) handleClankerNoticePreview(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	var body struct {
		Kind     string `json:"kind"`
		Message  string `json:"message"`
		Addendum string `json:"addendum"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	if len(body.Message) > config.MaxClankerRequestedMessageLen {
		jsonError(w, "the notice exceeds the 4000-byte limit", http.StatusBadRequest)
		return
	}
	kind := strings.TrimSpace(body.Kind)
	if kind != config.ClankerActionClose.String() && kind != config.ClankerActionPark.String() {
		jsonError(w, "kind must be close or park", http.StatusBadRequest)
		return
	}
	// Both cases the built-in wording splits on (hivecommons/hive#28580): a
	// PR that links an example issue, and one that links none, so the operator
	// sees each wording that would be posted.
	contributeURL := ""
	if s != nil && s.deps != nil && s.deps.Config != nil {
		contributeURL = s.deps.Config.ClankerContributeURL()
	}
	rendered := github.RenderClankerNoticePreview(config.ClankerAction(kind), body.Message, []int{123}, body.Addendum, contributeURL)
	renderedWithoutLinkedIssues := github.RenderClankerNoticePreview(config.ClankerAction(kind), body.Message, nil, body.Addendum, contributeURL)
	jsonResponse(w, map[string]any{"rendered": rendered, "renderedWithoutLinkedIssues": renderedWithoutLinkedIssues})
}

// clankerRTSnapshot is the hive-wide clanker policy as the audit records it:
// the effective values, so before and after are comparable.
func clankerRTSnapshot(rt config.ReporterTrustConfig) map[string]any {
	return map[string]any{
		"action":        rt.EffectiveClankerRequestedAction().String(),
		"approvedTiers": clankerEffectiveApprovedTiers(rt),
		"approvedUsers": clankerUsersPayload(rt.ClankerRequestedApprovedUsers),
		"closeMessage":  rt.ClankerRequestedCloseMessage,
		"parkMessage":   rt.ClankerRequestedParkMessage,
	}
}

// clankerRepoSnapshot is every repository's clanker overrides, keyed by repo,
// for the Repos save's before/after audit. Repositories with no override are
// omitted.
func clankerRepoSnapshot(policies []config.RepoPolicy) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, rp := range policies {
		v := map[string]any{}
		if rp.ClankerRequestedAction != nil {
			v["action"] = strings.TrimSpace(*rp.ClankerRequestedAction)
		}
		if rp.ClankerRequestedApprovedTiers != nil {
			v["approvedTiers"] = append([]string{}, (*rp.ClankerRequestedApprovedTiers)...)
		}
		if len(rp.ClankerRequestedApprovedUsers) > 0 {
			v["approvedUsers"] = clankerUsersPayload(rp.ClankerRequestedApprovedUsers)
		}
		if rp.ClankerRequestedCloseMessage != nil {
			v["closeMessage"] = *rp.ClankerRequestedCloseMessage
		}
		if rp.ClankerRequestedParkMessage != nil {
			v["parkMessage"] = *rp.ClankerRequestedParkMessage
		}
		if len(v) > 0 {
			out[rp.Repo] = v
		}
	}
	return out
}

// clankerBeforeAfterAudit renders a before -> after JSON pair for the audit
// detail, recording who changed what and at what scope.
func clankerBeforeAfterAudit(before, after any) string {
	b, _ := json.Marshal(before)
	a, _ := json.Marshal(after)
	return string(b) + " -> " + string(a)
}
