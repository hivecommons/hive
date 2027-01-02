package dashboard

import (
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard/collect"
	"github.com/hivecommons/hive/pkg/github"
)

// The hook vocabulary's merge path for a merge the hive did not perform
// itself; the hive's own paths keep their github.PRAuditPath* value.
const prHookMergePathExternal = "external"

// prHookExternal* mirror the actor classifications prTerminalMergeAttribution
// (pkg/github/prchurn.go) writes into an observed merge's path= detail: the
// hive, another bot, a person, or an actor the poller could not read.
const (
	prHookExternalOtherAutomation = "other_automation"
	prHookExternalHuman           = "human"
	prHookExternalUnknown         = "unknown"
)

// prMergeOperatorTTL bounds how long a direct dashboard merge's operator is
// remembered. The pr_merged audit line is written inside the merge call, so
// the operator has to be noted just before it; the fallback lookup of the
// repo_item_decision_merge audit row covers the rebase-then-merge path, where
// that row is recorded before the merge actually happens.
const prMergeOperatorTTL = 2 * time.Minute

// prMergeOperatorNote remembers who asked for one dashboard merge.
type prMergeOperatorNote struct {
	user string
	at   time.Time
}

// PRTransitionFacts is the hook-visible description of one accepted
// terminal PR audit entry: the repository (typed, owner/name) and the attrs.*
// map the pr_merged and pr_closed catalog entries document.
type PRTransitionFacts struct {
	Repo  string
	Attrs map[string]string
}

// AddPRTransitionHooks appends the operator-notice hook observers (#25212) to
// the audit log's pr_merged and pr_closed observers. It first builds the
// merged ledger, which owns slot 0 of both observer slices, so appending
// never displaces the ledger's own registration. Callers are the boot wiring
// in cmd/hive; a nil hook is ignored.
func (s *Server) AddPRTransitionHooks(onMerged, onClosed func(AuditEntry)) {
	if s == nil {
		return
	}
	// Builds the ledger and installs its slot-0 observers (merged_ledger_server.go).
	s.mergedLedger()
	if s.audit == nil {
		return
	}
	s.audit.AddPRMergedHook(onMerged)
	s.audit.AddPRClosedHook(onClosed)
}

// NoteDashboardMergeOperator records who asked for a direct dashboard merge.
// It must be called BEFORE the merge: the pr_merged audit entry is written by
// the merge call itself, while the repo_item_decision_merge row that
// otherwise names the operator is written only after the merge returns.
func (s *Server) NoteDashboardMergeOperator(repo string, number int, user string) {
	user = strings.TrimSpace(user)
	if s == nil || number <= 0 || user == "" {
		return
	}
	key := prMergeOperatorKey(repo, number)
	now := time.Now()
	s.prMergeOperatorMu.Lock()
	defer s.prMergeOperatorMu.Unlock()
	if s.prMergeOperators == nil {
		s.prMergeOperators = map[string]prMergeOperatorNote{}
	}
	for k, note := range s.prMergeOperators {
		if now.Sub(note.at) > prMergeOperatorTTL {
			delete(s.prMergeOperators, k)
		}
	}
	s.prMergeOperators[key] = prMergeOperatorNote{user: user, at: now}
}

// takeDashboardMergeOperator returns and forgets the operator noted for
// repo#number, if it is still fresh. The merge path prefers the
// repo_item_decision_merge audit row (the rebase-then-merge order) and falls
// back here for a direct merge.
func (s *Server) takeDashboardMergeOperator(repo string, number int) string {
	if s == nil {
		return ""
	}
	key := prMergeOperatorKey(repo, number)
	s.prMergeOperatorMu.Lock()
	defer s.prMergeOperatorMu.Unlock()
	note, ok := s.prMergeOperators[key]
	if !ok {
		return ""
	}
	delete(s.prMergeOperators, key)
	if time.Since(note.at) > prMergeOperatorTTL {
		return ""
	}
	return note.user
}

func prMergeOperatorKey(repo string, number int) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number)
}

// PRTransitionFacts builds the hook attributes for one accepted
// pr_merged or pr_closed audit entry. It decodes the entry's key=value detail
// (repo, number, path, actor), qualifies the repository the way the merged
// ledger does, and fills a PR's title, URL, author and author kind from the
// last stage-tracker body, which still held the row when the terminal fact
// was written. Everything is best effort and answers no GitHub call; ok is
// false only when the entry carries no usable repository or PR number.
func (s *Server) PRTransitionAttributes(e AuditEntry) (PRTransitionFacts, bool) {
	if s == nil {
		return PRTransitionFacts{}, false
	}
	repo, ok := collect.AuditEntryRepo(e)
	if !ok || strings.TrimSpace(repo) == "" {
		repo = e.Repo
	}
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return PRTransitionFacts{}, false
	}
	repo = s.mergedRepoQualifier()(repo)

	detail := parseAuditDetailAttrs(e.Detail)
	number := e.Target
	if number <= 0 {
		number, _ = strconv.Atoi(strings.TrimSpace(detail["number"]))
	}
	if number <= 0 {
		return PRTransitionFacts{}, false
	}

	attrs := map[string]string{
		"number":      strconv.Itoa(number),
		"observed_at": transitionObservedAt(e.Timestamp),
		"title":       "",
		"url":         "",
		"author":      "",
		"author_kind": "",
	}
	if title, url, author, kind, ok := s.prTransitionIdentity(repo, number); ok {
		attrs["title"] = title
		attrs["url"] = url
		attrs["author"] = author
		attrs["author_kind"] = kind
	}

	actor := strings.TrimSpace(detail["actor"])
	path := strings.ToLower(strings.TrimSpace(detail["path"]))
	switch e.Action {
	case github.AuditActionPRMerged:
		attrs["merge_path"] = prHookMergePath(path)
		attrs["merged_by"] = s.prHookMergedBy(repo, number, path, actor)
	case github.AuditActionPRClosed:
		attrs["closed_by"] = prHookClosedBy(path, actor)
	default:
		return PRTransitionFacts{}, false
	}
	return PRTransitionFacts{Repo: repo, Attrs: attrs}, true
}

// prHookMergePath maps the audit entry's path= onto the hook vocabulary:
// the hive's own paths pass through, and anything else (an observed merge's
// hive/human/other_automation/unknown attribution) is "external".
func prHookMergePath(path string) string {
	switch path {
	case github.PRAuditPathSweep, github.PRAuditPathQueue, github.PRAuditPathRelay,
		github.PRAuditPathForge, github.PRAuditPathDashboard:
		return path
	default:
		return prHookMergePathExternal
	}
}

// prHookMergedBy names who merged a PR: the hive for its own paths, the
// dashboard operator for a dashboard merge, or the terminal-enrichment actor
// for an external merge whose attribution says a person or another bot did it.
func (s *Server) prHookMergedBy(repo string, number int, path, actor string) string {
	switch path {
	case github.PRAuditPathSweep, github.PRAuditPathQueue,
		github.PRAuditPathRelay, github.PRAuditPathForge:
		return MergedByHive
	case github.PRAuditPathDashboard:
		if op := s.dashboardMergeOperator(repo, number); op != "" {
			return op
		}
		if op := s.takeDashboardMergeOperator(repo, number); op != "" {
			return op
		}
		if a := cleanHookActor(actor); a != "" {
			return a
		}
		// The hive's App performed the merge; the operator was not recorded.
		return MergedByHive
	case github.PRMergeAttributionHive:
		return MergedByHive
	case prHookExternalHuman, prHookExternalOtherAutomation:
		return cleanHookActor(actor)
	default: // prHookExternalUnknown, or a path an older writer left empty
		return ""
	}
}

// prHookClosedBy names who closed a PR without merging: the hive for its own
// close paths, or the terminal-enrichment actor for an observed close.
func prHookClosedBy(path, actor string) string {
	switch path {
	case github.PRAuditPathSweep, github.PRAuditPathQueue, github.PRAuditPathRelay,
		github.PRAuditPathForge, github.PRAuditPathDashboard, github.PRMergeAttributionHive:
		return MergedByHive
	case prHookExternalHuman, prHookExternalOtherAutomation:
		return cleanHookActor(actor)
	default:
		return ""
	}
}

// dashboardMergeOperator finds the operator named by the
// repo_item_decision_merge audit row for repo#number, which the
// rebase-then-merge path records before the merge runs.
func (s *Server) dashboardMergeOperator(repo string, number int) string {
	if s == nil || s.audit == nil {
		return ""
	}
	for _, e := range s.audit.Recent(0) { // newest first
		if e.Action != auditRepoItemDecisionMerge {
			continue
		}
		entryRepo, ok := collect.AuditEntryRepo(e)
		if !ok || !auditRepoMatches(entryRepo, repo) {
			continue
		}
		n := e.Target
		if n <= 0 {
			n, _ = strconv.Atoi(strings.TrimSpace(parseAuditDetailAttrs(e.Detail)["number"]))
		}
		if n != number {
			continue
		}
		if user := strings.TrimSpace(e.User); user != "" && !auditPseudoUsers[user] {
			return user
		}
	}
	return ""
}

func cleanHookActor(actor string) string {
	actor = strings.TrimSpace(actor)
	if actor == "" || strings.EqualFold(actor, prHookExternalUnknown) {
		return ""
	}
	return actor
}

// transitionObservedAt normalizes an audit timestamp to RFC3339 in UTC; an
// entry whose timestamp cannot be parsed keeps the writer's value.
func transitionObservedAt(ts string) string {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(ts))
	if err != nil {
		return ts
	}
	return t.UTC().Format(time.RFC3339)
}

// prTransitionIdentity reads a PR's title, URL, author and author kind from
// the last stage-tracker body, then from the status snapshot. Both are the
// best effort the merged ledger's enrichment uses: a terminal PR that dropped
// out of the cached body keeps whatever the source knew.
func (s *Server) prTransitionIdentity(repo string, number int) (title, url, author, kind string, ok bool) {
	if it, found := s.stageTrackerCachedPR(repo, number); found {
		title, url, author = it.Title, it.URL, strings.TrimSpace(it.Author)
		kind = it.AuthorKind
		if kind == "" && author != "" {
			// The tracker's own classification, from the labels the row kept.
			kind, _ = stageTrackerAuthorKind(it.Labels, author, false, false, false)
		}
		return title, url, author, kind, true
	}
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status == nil {
		return "", "", "", "", false
	}
	for _, r := range status.Repos {
		if !strings.EqualFold(overviewRepoName(r), repo) && !strings.EqualFold(r.Name, repo) {
			continue
		}
		for _, it := range repoOpenItems(r) {
			if it.Kind != "pr" || it.Number != number {
				continue
			}
			title, url, author = it.PR.pr.Title, it.PR.pr.URL, strings.TrimSpace(it.PR.pr.Author)
			if it.Sidelined {
				title, url, author = it.WorkPR.Title, it.WorkPR.URL, strings.TrimSpace(it.WorkPR.Author)
			}
			if author != "" {
				kind, _ = stageTrackerAuthorKind(nil, author, false, false, false)
			}
			return title, url, author, kind, true
		}
	}
	return "", "", "", "", false
}
