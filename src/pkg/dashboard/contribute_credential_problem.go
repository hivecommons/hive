package dashboard

import (
	"sort"
	"strings"
	"time"
)

// Per-contributor credential problem (hivecommons/hive#24385).
//
// A blocked verdict whose reason is the contributor's own tooling or
// credential (token rejected by an org's lifetime policy, a PAT the org
// refuses, a pull request their token could not open) is not a block on the
// issue: the hub books it idle and lifts the `blocked` label the relay applied
// (contribute_blocked_tooling.go), so the issue stays queued for everyone else.
// That is the issue's side. This file is the contributor's side: the hub
// remembers the latest such report for the contributor account, and GET
// /api/contributors shows it on their Operations row, so the person whose
// token is broken can see it and fix it instead of the failure vanishing into
// the hub log.
//
// The record is in memory only and bounded: one entry per contributor
// account, kept for contributorCredentialProblemTTL, cleared as soon as that
// contributor's next pull request is verified (their token works again).

const (
	// contributorCredentialProblemTTL is how long a reported credential
	// problem stays on the contributor's row without a newer report.
	contributorCredentialProblemTTL = 72 * time.Hour
	// contributorCredentialProblemLimit bounds the in-memory map; past it the
	// oldest reports are dropped first.
	contributorCredentialProblemLimit = 1024
)

// ContributorCredentialProblemView is the latest blocked verdict the hub
// released because its reason was the contributor's own tooling or
// credential, as GET /api/contributors shows it.
type ContributorCredentialProblemView struct {
	Repo   string `json:"repo,omitempty"`
	Number int    `json:"number,omitempty"`
	Reason string `json:"reason,omitempty"`
	At     string `json:"at"`
	at     time.Time
}

// recordContributorCredentialProblem remembers a released tooling-blocked
// verdict against the contributor identity (contributorFlapIdentity).
func (h *ContributeWSHub) recordContributorCredentialProblem(identity string, task *WSTaskAssign, reason string, now time.Time) {
	identity = strings.TrimSpace(identity)
	if h == nil || identity == "" {
		return
	}
	view := ContributorCredentialProblemView{
		Reason: truncateFailureReason(redactTokens(sanitizeReportedReason(reason))),
		At:     now.UTC().Format(time.RFC3339),
		at:     now,
	}
	if task != nil {
		view.Repo = task.Repo
		view.Number = task.Number
	}
	h.credentialProblemsMu.Lock()
	defer h.credentialProblemsMu.Unlock()
	if h.credentialProblems == nil {
		h.credentialProblems = make(map[string]ContributorCredentialProblemView)
	}
	h.credentialProblems[identity] = view
	if len(h.credentialProblems) <= contributorCredentialProblemLimit {
		return
	}
	keys := make([]string, 0, len(h.credentialProblems))
	for k := range h.credentialProblems {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return h.credentialProblems[keys[i]].at.Before(h.credentialProblems[keys[j]].at)
	})
	for _, k := range keys[:len(keys)-contributorCredentialProblemLimit] {
		delete(h.credentialProblems, k)
	}
}

// clearContributorCredentialProblem forgets the contributor's report: a
// verified pull request shows their credential works again.
func (h *ContributeWSHub) clearContributorCredentialProblem(identity string) {
	if h == nil || identity == "" {
		return
	}
	h.credentialProblemsMu.Lock()
	delete(h.credentialProblems, identity)
	h.credentialProblemsMu.Unlock()
}

// CredentialProblems returns the reports still current at now, keyed by
// contributor identity (the ContributorID for every registered contributor).
func (h *ContributeWSHub) CredentialProblems(now time.Time) map[string]*ContributorCredentialProblemView {
	if h == nil {
		return nil
	}
	out := make(map[string]*ContributorCredentialProblemView)
	h.credentialProblemsMu.Lock()
	defer h.credentialProblemsMu.Unlock()
	for k, v := range h.credentialProblems {
		if now.Sub(v.at) >= contributorCredentialProblemTTL {
			delete(h.credentialProblems, k)
			continue
		}
		view := v
		out[k] = &view
	}
	return out
}
