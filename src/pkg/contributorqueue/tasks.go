package contributorqueue

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/contributortrust"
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
		// Labels first: they rule out most issues without the comment read
		// a store may have left for later (Issue.CommentsOmitted).
		if seen[is.Ref] || !s.labelsOffer(agent, is) {
			continue
		}
		if is, err = s.withComments(ctx, is); err != nil {
			return nil, err
		}
		if s.offerable(is, now) != nil {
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

// labelsOffer reports whether the labels alone leave the issue claimable by
// agent. offerable has the last word, once the comments are read.
func (s *Service) labelsOffer(agent Agent, is Issue) bool {
	if holdLabel(is.Labels) != "" || contributortrust.ReservedForPeople(is.Labels) {
		return false
	}
	// A blocked issue stays stage/010-actionable (the block parks the item,
	// not the stage), so the label is the only thing that says it is
	// nobody's turn (hivecommons/hive#29523).
	if hasLabel(is.Labels, BlockedLabel) {
		return false
	}
	switch Stage(is.Labels) {
	case StageActionable:
	case StageClaimed:
		// Only a lapsed contributor claim is offered from 020, and it wears
		// the claimed-by label.
		if !hasLabel(is.Labels, ClaimedByLabel) {
			return false
		}
	default:
		return false
	}
	if !s.opts.AllowUnapproved && !hasLabel(is.Labels, ApprovedDirectionLabel) {
		return false
	}
	return tierAllows(agent.Tier, describe(is).TrustTierRequired)
}

// withComments returns is with its comments, reading the issue again when
// the store's listing left them out.
func (s *Service) withComments(ctx context.Context, is Issue) (Issue, error) {
	if !is.CommentsOmitted {
		return is, nil
	}
	return s.store.Issue(ctx, is.Ref)
}

// offerable returns why the issue may not be claimed right now, or nil. An
// issue a departed writer left at stage/020-claimed with an expired
// external claim is offerable: Claim expires it on the way in.
func (s *Service) offerable(is Issue, now time.Time) error {
	if is.Closed {
		return &ErrClosed{Ref: is.Ref}
	}
	if l := holdLabel(is.Labels); l != "" {
		return &ErrHeld{Ref: is.Ref, Label: l}
	}
	if contributortrust.ReservedForPeople(is.Labels) || Stage(is.Labels) == StageNeedsDecision {
		return &ErrHeld{Ref: is.Ref, Label: NeedsHumanLabel}
	}
	if hasLabel(is.Labels, BlockedLabel) {
		return &ErrBlocked{Ref: is.Ref, Label: BlockedLabel}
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
	t := Task{Ref: is.Ref, Title: is.Title, URL: is.URL, Scope: "unknown", TrustTierRequired: string(contributortrust.RequiredTier(is.Labels)),
		NoteRequired: contributortrust.ClaimNeedsNote(is.Labels)}
	t.Labels = append([]string(nil), is.Labels...)
	sort.Strings(t.Labels)
	for _, l := range is.Labels {
		if m := sizeLabel.FindStringSubmatch(l); m != nil {
			t.Scope = m[1]
		}
	}
	inSection := false
	sectionStart := 0
	for _, line := range strings.Split(is.Body, "\n") {
		if m := checkboxLine.FindStringSubmatch(line); m != nil {
			t.Acceptance = append(t.Acceptance, strings.TrimSpace(m[1]))
			continue
		}
		if acceptanceHd.MatchString(line) {
			inSection = true
			sectionStart = len(t.Acceptance)
			if _, rest, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(rest) != "" {
				t.Acceptance = append(t.Acceptance, strings.TrimSpace(rest))
			}
			continue
		}
		if inSection {
			// Only an unindented "#" is a heading: a wrapped bullet can
			// continue on an indented line that starts with an issue number.
			if strings.HasPrefix(line, "#") {
				inSection = false
				continue
			}
			line = strings.TrimSpace(line)
			// Skip blank lines after the heading, but end the section once
			// it has contributed a criterion, including inline text or a checkbox.
			if line == "" {
				inSection = len(t.Acceptance) == sectionStart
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
