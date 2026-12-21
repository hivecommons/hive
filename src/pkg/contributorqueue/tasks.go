package contributorqueue

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ListTasks reads the issues at stage/010-actionable in repo, plus the ones
// at stage/020-claimed whose external claim has expired (staleClaim), and
// returns the ones agent may claim: in a repository its enrollment grants,
// approved (unless AllowUnapproved), not held, not parked for a person, not
// claimed by anyone, and within its trust tier. limit > 0 truncates. On a
// repository a hive-lite spoke serves, it lists only what the spoke would
// lease (hivelitequeue.Offerable), since a claim there needs its lease.
func (s *Service) ListTasks(ctx context.Context, agent Agent, repo string, limit int) ([]Task, error) {
	if err := checkAgent(agent, repo); err != nil {
		return nil, err
	}
	spoke, err := s.spokeFor(agent, repo)
	if err != nil {
		return nil, err
	}
	issues, err := s.store.ListIssues(ctx, repo, StageActionable)
	if err != nil {
		return nil, err
	}
	claimed, err := s.store.ListIssues(ctx, repo, StageClaimed)
	if err != nil {
		return nil, err
	}
	issues = append(issues, claimed...)
	now := s.opts.Now()
	var tasks []Task
	seen := map[Ref]bool{}
	for _, is := range issues {
		if seen[is.Ref] || s.offerable(is, now) != nil {
			continue
		}
		if spoke != nil && spokeOfferable(is, now) != nil {
			continue
		}
		seen[is.Ref] = true
		t := describe(is)
		if !tierAllows(agent.Tier, t.TrustTierRequired) {
			continue
		}
		tasks = append(tasks, t)
		if limit > 0 && len(tasks) == limit {
			break
		}
	}
	return tasks, nil
}

// offerable returns why the issue may not be claimed right now, or nil. An
// issue a departed writer left at stage/020-claimed with an expired
// external claim is offerable: Claim expires it on the way in.
func (s *Service) offerable(is Issue, now time.Time) error {
	if l := holdLabel(is.Labels); l != "" {
		return &ErrHeld{Ref: is.Ref, Label: l}
	}
	if hasLabel(is.Labels, NeedsHumanLabel) || Stage(is.Labels) == StageNeedsDecision {
		return &ErrHeld{Ref: is.Ref, Label: NeedsHumanLabel}
	}
	_, stale := staleClaim(is, s.opts.TTL, s.opts.LedgerAuthor, now)
	if Stage(is.Labels) != StageActionable && !stale {
		return &ErrIllegalTransition{Ref: is.Ref, Current: Stage(is.Labels), To: StageClaimed}
	}
	for _, l := range is.Labels {
		if strings.HasPrefix(strings.ToLower(l), ClaimedByPrefix) && !(stale && strings.EqualFold(l, ClaimedByLabel)) {
			return &ErrClaimed{Ref: is.Ref, Holder: l}
		}
	}
	if who, _, ok := holder(is, s.opts.TTL, s.opts.LedgerAuthor, now); ok {
		return &ErrClaimed{Ref: is.Ref, Holder: who}
	}
	if !s.opts.AllowUnapproved && !hasLabel(is.Labels, ApprovedDirectionLabel) {
		return &ErrNotApproved{Ref: is.Ref}
	}
	return nil
}

var (
	checkboxLine = regexp.MustCompile(`^\s*[-*]\s*\[[ xX]\]\s*(.+)$`)
	acceptanceHd = regexp.MustCompile(`(?i)^\s*(#+\s*)?(done when|acceptance( criteria)?)\b`)
	backtickPath = regexp.MustCompile("`([A-Za-z0-9_./-]+/[A-Za-z0-9_.-]+)`")
	sizeLabel    = regexp.MustCompile(`(?i)^size/(.+)$`)
)

// describe turns an offerable issue into the task list_tasks returns.
func describe(is Issue) Task {
	t := Task{Ref: is.Ref, Title: is.Title, URL: is.URL, Scope: "unknown", TrustTierRequired: TierContributor}
	t.Labels = append([]string(nil), is.Labels...)
	sort.Strings(t.Labels)
	for _, l := range is.Labels {
		if m := sizeLabel.FindStringSubmatch(l); m != nil {
			t.Scope = m[1]
		}
	}
	switch {
	case hasLabel(is.Labels, "security"):
		t.TrustTierRequired = TierMaintainerSponsored
	case hasLabel(is.Labels, ApprovedDirectionLabel):
		t.TrustTierRequired = TierNewcomer
	}
	inSection := false
	for _, line := range strings.Split(is.Body, "\n") {
		if m := checkboxLine.FindStringSubmatch(line); m != nil {
			t.Acceptance = append(t.Acceptance, strings.TrimSpace(m[1]))
			continue
		}
		if acceptanceHd.MatchString(line) {
			inSection = true
			if _, rest, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(rest) != "" {
				t.Acceptance = append(t.Acceptance, strings.TrimSpace(rest))
			}
			continue
		}
		if inSection {
			if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
				inSection = false
				continue
			}
			t.Acceptance = append(t.Acceptance, strings.TrimSpace(strings.TrimLeft(line, " -*")))
		}
	}
	seen := map[string]bool{}
	for _, m := range backtickPath.FindAllStringSubmatch(is.Body, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			t.Files = append(t.Files, m[1])
		}
	}
	return t
}
