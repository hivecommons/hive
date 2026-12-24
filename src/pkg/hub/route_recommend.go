package hub

import (
	"encoding/json"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Route recommendations (hivecommons/hive#26148, RFC #5691 slice 5).
//
// POST /api/route answers "which spoke should take this repo?" by ranking the
// fleet's spokes with the signals slices 1–3 put in the registry: the spoke's
// charter, the org it already covers, whether the repo is already claimed,
// provider headroom, GitHub App budget pressure, and heartbeat freshness.
//
// The router is RECOMMENDATION-ONLY. It never writes spoke config: a spoke's
// repo list is its own config, and a hub-side write would create a split
// brain that the next spoke deploy silently resolves the wrong way. A future
// write mode would need an explicit per-spoke opt-in (the spoke delegating,
// not the hub asserting) and is deliberately not built here.

// Route recommendation outcomes.
const (
	// routeStatusRecommended: one eligible spoke clearly fits best.
	routeStatusRecommended = "recommended"
	// routeStatusUnassigned: no spoke fits with enough confidence (no
	// positive fit signal, a tie at the top, or no eligible spoke at all).
	// The operator decides; the router does not guess.
	routeStatusUnassigned = "unassigned"
	// routeStatusRefused: the repo is already claimed and the request did
	// not allow a shared assignment. Operator-chosen overlap is a warning
	// plus allowlist case (phase 1, #5705); router-chosen overlap is a
	// refusal.
	routeStatusRefused = "refused"
)

// Route reason signals, one per ranking input, so a consumer can filter or
// render the reasons without parsing the detail text.
const (
	routeSignalCharter     = "charter"
	routeSignalOrgCoverage = "org_coverage"
	routeSignalRepoOverlap = "repo_overlap"
	routeSignalHeadroom    = "headroom"
	routeSignalAppBudget   = "app_budget"
	routeSignalFreshness   = "freshness"
)

// Route scoring weights. Fit signals (charter, org coverage) are positive;
// capacity signals (headroom, App budget) only ever subtract or add a little,
// because capacity changes hourly while a repo assignment is long-lived — a
// spoke that fits the repo but is busy right now is still the better home.
const (
	routeWeightOrgCoverage      = 3
	routeWeightCharterToken     = 2
	routeMaxCharterTokens       = 2
	routeWeightHeadroomOK       = 1
	routeWeightHeadroomDegraded = -1
	routeWeightExhausted        = -3
	routeWeightAppPressure      = -1
)

// routeFreshBound is how recent a spoke's last heartbeat must be for it to be
// recommended. A spoke that stopped beating may be dead; recommending it would
// send a repo nowhere. Same bound the headroom and App-budget aggregates use
// for their readings.
const routeFreshBound = 30 * time.Minute

// routeMaxBodyBytes bounds the request body.
const routeMaxBodyBytes = 8 << 10

// routeMaxDescriptionRunes bounds the optional free-text hint.
const routeMaxDescriptionRunes = 500

// routeIdentRE is the GitHub owner / repo name alphabet.
var routeIdentRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// routeHostRE is a bare hostname (optionally with a port).
var routeHostRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,252})(:[0-9]{1,5})?$`)

// RouteRequest is the POST /api/route body. Repo may be a bare name (with Org)
// or an "owner/repo" path (Org then optional, and must agree when given).
type RouteRequest struct {
	GitHubHost string `json:"github_host"`
	Org        string `json:"org"`
	Repo       string `json:"repo"`
	// Description is an optional free-text hint about the repo (for example
	// its GitHub description or topics) matched against spoke charters.
	Description string `json:"description,omitempty"`
	// AllowShared lets the router recommend a repo another spoke already
	// claims. Without it a claimed repo is refused.
	AllowShared bool `json:"allow_shared,omitempty"`
}

// RouteReason is one ranking input's contribution to a candidate's score.
type RouteReason struct {
	Signal string `json:"signal"`
	Effect int    `json:"effect"`
	Detail string `json:"detail"`
}

// RouteCandidate is one spoke the router considered.
type RouteCandidate struct {
	HiveID        string `json:"hive_id"`
	Name          string `json:"name,omitempty"`
	Charter       string `json:"charter,omitempty"`
	CharterSource string `json:"charter_source,omitempty"`
	Score         int    `json:"score"`
	// Eligible is false for a spoke that cannot be recommended at all (its
	// heartbeat is stale); it is still listed so the operator sees why.
	Eligible bool          `json:"eligible"`
	Reasons  []RouteReason `json:"reasons"`
	// fit is the sum of the positive fit signals; the router recommends only
	// a spoke with fit > 0.
	fit int
}

// RouteTarget is the canonical repo the recommendation is about.
type RouteTarget struct {
	GitHubHost string `json:"github_host"`
	Repo       string `json:"repo"`
}

// RouteRecommendation is the POST /api/route response.
type RouteRecommendation struct {
	Target RouteTarget `json:"target"`
	Status string      `json:"status"`
	// Recommended is the chosen spoke's hive id when Status is recommended.
	Recommended string `json:"recommended,omitempty"`
	Reason      string `json:"reason"`
	// ClaimedBy lists the spokes already claiming the repo.
	ClaimedBy  []OverlapClaim   `json:"claimed_by,omitempty"`
	Candidates []RouteCandidate `json:"candidates"`
	// RecommendationOnly is always true: nothing in the fleet was changed.
	RecommendationOnly bool   `json:"recommendation_only"`
	UpdatedAt          string `json:"updated_at"`
}

// normalizeRouteRequest validates a request and resolves it to (host, owner,
// "owner/repo"). The error string is safe to return to the caller.
func normalizeRouteRequest(req RouteRequest) (host, owner, repo string, errMsg string) {
	host = strings.ToLower(strings.TrimSpace(req.GitHubHost))
	if host == "" {
		host = publicGitHubHost
	}
	if !routeHostRE.MatchString(host) {
		return "", "", "", "github_host must be a bare hostname"
	}
	org := strings.TrimSpace(req.Org)
	raw := strings.TrimSpace(req.Repo)
	if refHost := repoRefHost(raw); refHost != "" {
		if !sameGitHubHost(refHost, host) && strings.TrimSpace(req.GitHubHost) != "" {
			return "", "", "", "repo URL host does not match github_host"
		}
		host = strings.ToLower(refHost)
	}
	path := stripRepoRefHost(raw)
	if path == "" {
		return "", "", "", "repo is required"
	}
	parts := strings.Split(path, "/")
	var name string
	switch len(parts) {
	case 1:
		if org == "" {
			return "", "", "", "org is required when repo is a bare name"
		}
		owner, name = org, parts[0]
	case 2:
		owner, name = parts[0], parts[1]
		if org != "" && !strings.EqualFold(org, owner) {
			return "", "", "", "org does not match the repo's owner"
		}
	default:
		return "", "", "", "repo must be a name or an owner/repo path"
	}
	if !routeIdentRE.MatchString(owner) || !routeIdentRE.MatchString(name) {
		return "", "", "", "org and repo must be GitHub owner and repository names"
	}
	if strings.EqualFold(owner, placeholderRepoSentinel) || strings.EqualFold(name, placeholderRepoSentinel) {
		return "", "", "", "placeholder is not a real repository"
	}
	if utf8.RuneCountInString(req.Description) > routeMaxDescriptionRunes {
		return "", "", "", "description is too long"
	}
	return host, owner, owner + "/" + name, ""
}

// routeStopwords are words too common in charters and repo names to signal
// fit.
var routeStopwords = map[string]bool{
	"and": true, "the": true, "for": true, "with": true, "of": true, "all": true,
	"our": true, "its": true, "this": true, "that": true, "from": true, "into": true,
	"repo": true, "repos": true, "repository": true, "project": true, "projects": true,
	"hive": true, "spoke": true, "work": true, "other": true, "misc": true,
}

// routeTokens splits text into lower-cased word tokens for charter matching,
// dropping short words and stopwords and folding a plural "s" so "images"
// matches an "image-builder" repo.
func routeTokens(text string) map[string]bool {
	out := map[string]bool{}
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	for _, w := range words {
		if len(w) > 4 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") {
			w = strings.TrimSuffix(w, "s")
		}
		if len(w) < 3 || routeStopwords[w] {
			continue
		}
		out[w] = true
	}
	return out
}

// routeIsPlaceholder reports whether a registry entry is an unclaimed pool
// slot, which manages no work and is never a routing candidate. Mirrors
// isPlaceholderEntry on the registry-level fields available here.
func routeIsPlaceholder(h RegistryEntry) bool {
	if h.ProvStatus == statusAvailable {
		return true
	}
	if h.ProvStatus == statusAssigned {
		return false
	}
	org := strings.TrimSpace(h.Org)
	return strings.EqualFold(org, placeholderRepoSentinel) || strings.HasPrefix(org, placeholderOrgPrefix)
}

// routeHeartbeatFresh reports whether the entry's last heartbeat is recent.
func routeHeartbeatFresh(h RegistryEntry, now time.Time) (bool, string) {
	if h.LastHeartbeat == "" {
		return false, "no heartbeat recorded"
	}
	t, err := time.Parse(time.RFC3339, h.LastHeartbeat)
	if err != nil {
		return false, "last heartbeat time unreadable"
	}
	age := now.Sub(t)
	if age > routeFreshBound {
		return false, "last heartbeat " + age.Round(time.Minute).String() + " ago; a spoke that stopped beating may be down"
	}
	return true, "heartbeat fresh"
}

// routeHeadroomReason derives the headroom signal for one spoke from the
// fleet's pool aggregates. A spoke can serve if any pool it draws from reads
// ok (the pool state is already computed over account-wide windows only, so a
// scoped model cap never reads as provider exhaustion).
func routeHeadroomReason(states []string) RouteReason {
	if len(states) == 0 {
		return RouteReason{Signal: routeSignalHeadroom, Effect: 0, Detail: "no provider headroom reported"}
	}
	allExhausted := true
	for _, s := range states {
		if s == fleetHeadroomStateOK {
			return RouteReason{Signal: routeSignalHeadroom, Effect: routeWeightHeadroomOK, Detail: "a provider pool has headroom"}
		}
		if s != fleetHeadroomStateExhausted {
			allExhausted = false
		}
	}
	if allExhausted {
		return RouteReason{Signal: routeSignalHeadroom, Effect: routeWeightExhausted, Detail: "every provider pool is exhausted"}
	}
	return RouteReason{Signal: routeSignalHeadroom, Effect: routeWeightHeadroomDegraded, Detail: "provider headroom readings degraded (" + strings.Join(dedupeSorted(states), ", ") + ")"}
}

// routeAppBudgetReason derives the App-budget signal from the spoke's
// installation aggregate state ("" when the spoke reports no App budget).
func routeAppBudgetReason(state string) RouteReason {
	switch state {
	case "":
		return RouteReason{Signal: routeSignalAppBudget, Effect: 0, Detail: "no GitHub App budget reported"}
	case fleetAppBudgetStateExhausted:
		return RouteReason{Signal: routeSignalAppBudget, Effect: routeWeightExhausted, Detail: "GitHub App installation budget exhausted"}
	case fleetAppBudgetStatePressure:
		return RouteReason{Signal: routeSignalAppBudget, Effect: routeWeightAppPressure, Detail: "GitHub App installation budget under pressure"}
	case fleetAppBudgetStateOK:
		return RouteReason{Signal: routeSignalAppBudget, Effect: 0, Detail: "GitHub App installation budget ok"}
	}
	return RouteReason{Signal: routeSignalAppBudget, Effect: 0, Detail: "GitHub App installation budget " + state}
}

func dedupeSorted(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// routeClaimLabel is a spoke's display label in reason text.
func routeClaimLabel(id, name string) string {
	if n := strings.TrimSpace(name); n != "" {
		return n
	}
	return id
}

// computeRouteRecommendation ranks the fleet's spokes for one repo. It reads
// the registry snapshot only and returns a recommendation; it changes
// nothing.
func computeRouteRecommendation(hives []RegistryEntry, req RouteRequest, host, owner, repo string, now time.Time) RouteRecommendation {
	rec := RouteRecommendation{
		Target:             RouteTarget{GitHubHost: host, Repo: repo},
		Candidates:         []RouteCandidate{},
		RecommendationOnly: true,
		UpdatedAt:          now.UTC().Format(time.RFC3339),
	}
	targetKey := repoClaimKey(host, repo)

	// Fleet-wide aggregates, computed once: a pool or installation state is
	// shared by every spoke drawing from it.
	headroomByHive := map[string][]string{}
	for _, p := range computeFleetHeadroom(hives, now) {
		for _, sp := range p.Spokes {
			headroomByHive[sp.HiveID] = append(headroomByHive[sp.HiveID], p.State)
		}
	}
	appBudgetByHive := map[string]string{}
	for _, inst := range computeFleetAppBudget(hives, now) {
		for _, sp := range inst.Spokes {
			appBudgetByHive[sp.HiveID] = inst.State
		}
	}

	targetTokens := routeTokens(owner + " " + strings.SplitN(repo, "/", 2)[1] + " " + req.Description)

	type considered struct {
		h      RegistryEntry
		claims map[string]RepoOverlap
	}
	var pool []considered
	seen := map[string]bool{}
	for _, h := range hives {
		id := strings.TrimSpace(h.ID)
		if id == "" || seen[id] || routeIsPlaceholder(h) {
			continue
		}
		// A spoke serves one GitHub instance; one on another host cannot
		// take this repo at all, so it is not a candidate.
		if !sameGitHubHost(h.GitHubHost, host) {
			continue
		}
		seen[id] = true
		claims := repoClaimsOf(h)
		if _, ok := claims[targetKey]; ok {
			rec.ClaimedBy = append(rec.ClaimedBy, OverlapClaim{ID: id, Name: strings.TrimSpace(h.Name)})
		}
		pool = append(pool, considered{h: h, claims: claims})
	}
	sort.Slice(rec.ClaimedBy, func(i, j int) bool { return rec.ClaimedBy[i].ID < rec.ClaimedBy[j].ID })

	var claimLabels []string
	for _, c := range rec.ClaimedBy {
		claimLabels = append(claimLabels, routeClaimLabel(c.ID, c.Name))
	}

	if len(rec.ClaimedBy) > 0 && !req.AllowShared {
		rec.Status = routeStatusRefused
		rec.Reason = repo + " is already managed by " + strings.Join(claimLabels, ", ") +
			"; the router does not assign an already-claimed repo unless the request sets allow_shared"
		return rec
	}

	for _, c := range pool {
		h := c.h
		if _, own := c.claims[targetKey]; own {
			// It already manages the repo; recommending it again is not a
			// new assignment.
			continue
		}
		cand := RouteCandidate{
			HiveID:        h.ID,
			Name:          strings.TrimSpace(h.Name),
			Charter:       h.Charter,
			CharterSource: h.CharterSource,
			Eligible:      true,
		}

		// Charter match.
		if strings.TrimSpace(h.Charter) == "" {
			cand.Reasons = append(cand.Reasons, RouteReason{Signal: routeSignalCharter, Effect: 0, Detail: "no charter"})
		} else {
			var matched []string
			for tok := range routeTokens(h.Charter) {
				if targetTokens[tok] {
					matched = append(matched, tok)
				}
			}
			sort.Strings(matched)
			if len(matched) == 0 {
				cand.Reasons = append(cand.Reasons, RouteReason{Signal: routeSignalCharter, Effect: 0, Detail: "charter does not mention this repo's terms"})
			} else {
				n := min(len(matched), routeMaxCharterTokens)
				eff := n * routeWeightCharterToken
				cand.fit += eff
				cand.Reasons = append(cand.Reasons, RouteReason{Signal: routeSignalCharter, Effect: eff, Detail: "charter matches: " + strings.Join(matched, ", ")})
			}
		}

		// Org coverage: the spoke already manages repos in the target org
		// on this host, or is configured for that org.
		orgRepos := 0
		for _, claim := range c.claims {
			if !sameGitHubHost(claim.Host, host) {
				continue
			}
			if o, _, ok := strings.Cut(claim.Repo, "/"); ok && strings.EqualFold(o, owner) {
				orgRepos++
			}
		}
		switch {
		case orgRepos > 0:
			cand.fit += routeWeightOrgCoverage
			cand.Reasons = append(cand.Reasons, RouteReason{Signal: routeSignalOrgCoverage, Effect: routeWeightOrgCoverage, Detail: "already manages " + itoa(orgRepos) + " repo(s) in " + owner})
		case strings.EqualFold(strings.TrimSpace(h.Org), owner):
			cand.fit += routeWeightOrgCoverage
			cand.Reasons = append(cand.Reasons, RouteReason{Signal: routeSignalOrgCoverage, Effect: routeWeightOrgCoverage, Detail: "configured for org " + owner})
		default:
			cand.Reasons = append(cand.Reasons, RouteReason{Signal: routeSignalOrgCoverage, Effect: 0, Detail: "covers no repo in " + owner})
		}

		// Repo overlap: only reachable with allow_shared.
		if len(claimLabels) > 0 {
			cand.Reasons = append(cand.Reasons, RouteReason{Signal: routeSignalRepoOverlap, Effect: 0, Detail: "shared assignment: also managed by " + strings.Join(claimLabels, ", ")})
		} else {
			cand.Reasons = append(cand.Reasons, RouteReason{Signal: routeSignalRepoOverlap, Effect: 0, Detail: "repo not claimed by any spoke"})
		}

		hr := routeHeadroomReason(headroomByHive[h.ID])
		ab := routeAppBudgetReason(appBudgetByHive[h.ID])
		cand.Reasons = append(cand.Reasons, hr, ab)

		fresh, detail := routeHeartbeatFresh(h, now)
		if !fresh {
			cand.Eligible = false
		}
		cand.Reasons = append(cand.Reasons, RouteReason{Signal: routeSignalFreshness, Effect: 0, Detail: detail})

		cand.Score = cand.fit + hr.Effect + ab.Effect
		rec.Candidates = append(rec.Candidates, cand)
	}

	sort.SliceStable(rec.Candidates, func(i, j int) bool {
		a, b := rec.Candidates[i], rec.Candidates[j]
		if a.Eligible != b.Eligible {
			return a.Eligible
		}
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		return a.HiveID < b.HiveID
	})

	var eligible []RouteCandidate
	for _, c := range rec.Candidates {
		if c.Eligible {
			eligible = append(eligible, c)
		}
	}
	switch {
	case len(eligible) == 0:
		rec.Status = routeStatusUnassigned
		rec.Reason = "no spoke on " + host + " with a fresh heartbeat can take this repo"
	case eligible[0].fit <= 0:
		rec.Status = routeStatusUnassigned
		rec.Reason = "no spoke's charter or org coverage fits " + repo + "; an operator should choose"
	case len(eligible) > 1 && eligible[1].Score == eligible[0].Score:
		rec.Status = routeStatusUnassigned
		rec.Reason = routeClaimLabel(eligible[0].HiveID, eligible[0].Name) + " and " +
			routeClaimLabel(eligible[1].HiveID, eligible[1].Name) + " fit equally well; an operator should choose"
	default:
		rec.Status = routeStatusRecommended
		rec.Recommended = eligible[0].HiveID
		rec.Reason = routeClaimLabel(eligible[0].HiveID, eligible[0].Name) + " fits " + repo + " best"
		if len(claimLabels) > 0 {
			rec.Reason += " (shared assignment: also managed by " + strings.Join(claimLabels, ", ") + ")"
		}
	}
	return rec
}

// handleRoute is POST /api/route: rank the fleet's spokes for a repo and
// recommend one (hivecommons/hive#26148, RFC #5691 slice 5). Admin-gated: the
// response carries the headroom and App-budget states the admin-only
// fleet-headroom and fleet-app-budget endpoints expose. Recommendation-only —
// the handler reads a registry snapshot and never writes anything.
func (s *HubServer) handleRoute(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, routeMaxBodyBytes)
	var req RouteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	host, owner, repo, errMsg := normalizeRouteRequest(req)
	if errMsg != "" {
		writeJSONError(w, http.StatusBadRequest, errMsg)
		return
	}
	s.mu.RLock()
	hives := make([]RegistryEntry, len(s.registry.Hives))
	copy(hives, s.registry.Hives)
	s.mu.RUnlock()
	rec := computeRouteRecommendation(hives, req, host, owner, repo, time.Now().UTC())
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rec)
}
