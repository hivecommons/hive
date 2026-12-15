package dashboard

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/spekmarker"
)

// Feature-issue publish (hivecommons/hive#23578, #23581, part of #23574).
// kind=feature files one feature issue that publishing releases at once, and
// decomposes a multi-task plan into ordered children with native blocked-by
// links. The helpers here are the shared child-link primitive, the feature
// label set, and the feature/parent/child body rendering.

// linkSessionChild links child as a native sub-issue of parent, reporting a
// failure on the child instead of stopping the publish.
func (s *Server) linkSessionChild(ctx context.Context, gh sessionPublishClient, repo string, parentNumber int, child sessionPublishedIssue) sessionPublishedIssue {
	switch {
	case child.Existed:
		child.LinkError = "an open issue with this title already existed; it was not linked"
	case child.id <= 0:
		child.LinkError = "GitHub returned no issue id to link"
	default:
		if err := gh.AddSubIssue(ctx, repo, parentNumber, child.id); err != nil {
			child.LinkError = redactTokens(err.Error())
		} else {
			child.Linked = true
		}
	}
	return child
}

// linkSessionBlockedBy records the declared blocked_by edges between the
// children as native GitHub dependencies, reporting a failed edge on the
// child instead of stopping the publish.
func (s *Server) linkSessionBlockedBy(ctx context.Context, gh sessionPublishClient, repo string, children []sessionPublishIssue, filed []sessionPublishedIssue) {
	for i, c := range children {
		for _, b := range c.BlockedBy {
			if b < 0 || b >= len(filed) || b == i {
				continue
			}
			blocker := filed[b]
			if blocker.id <= 0 {
				filed[i].BlockedByErrors = append(filed[i].BlockedByErrors, fmt.Sprintf("#%d: GitHub returned no issue id to link", blocker.Number))
				continue
			}
			if err := gh.AddBlockedBy(ctx, repo, filed[i].Number, blocker.id); err != nil {
				filed[i].BlockedByErrors = append(filed[i].BlockedByErrors, fmt.Sprintf("#%d: %s", blocker.Number, redactTokens(err.Error())))
			} else {
				filed[i].BlockedByLinked = append(filed[i].BlockedByLinked, blocker.Number)
			}
		}
	}
}

// featurePublishLabels is the label set a feature issue and its children
// carry: kind/feature, the admission label that sends trusted operator work
// straight to stage/010-actionable, and the configured labels the repository
// has. A feature publish never puts proposal, kind/design, hold or an epic
// label on the work (hivecommons/hive#23578); the only hold it adds is the
// one a dependent child wears until its blocked-by links exist
// (linkSessionChildBlockers, hivecommons/hive#23694).
func featurePublishLabels(configured []string) []string {
	labels := []string{"kind/feature", "triage/accepted"}
	seen := map[string]bool{"kind/feature": true, "triage/accepted": true}
	for _, label := range configured {
		key := strings.ToLower(strings.TrimSpace(label))
		switch key {
		case "", "epic", "hold", "proposal", "kind/design":
			continue
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		labels = append(labels, label)
	}
	return labels
}

// publishSessionFeature files one feature issue for a published spec. A plan
// with more than one task is decomposed at publish time into ordered children
// with native blocked-by links, and the parent stays a decomposed parent
// (umbrella marker, never claimed). A one-task plan (or no plan) is worked as
// the issue itself, so it carries a child marker and is claimable. Publishing
// is the release, so no approval step stands between the issue and the hive.
func (s *Server) publishSessionFeature(ctx context.Context, gh sessionPublishClient, repo string, res sessionPublishResult, plan sessionPublishPlan, configured []string, entry, note string) (sessionPublishResult, error) {
	res.Kind = plan.Kind
	labels := featurePublishLabels(configured)
	title := spekFeatureIssueTitle(plan.RFC.Title)

	if len(plan.Tasks) <= 1 {
		body, err := featureSingleIssueBody(plan.RFC.Body, plan.Tasks)
		if err != nil {
			return res, err
		}
		parent, err := s.publishSessionIssue(ctx, gh, repo, title, featureCredited(body+"\n\n---\n"+note), entry, labels)
		if err != nil {
			return res, fmt.Errorf("filing the feature issue: %w", err)
		}
		res.RFC = &parent
		return res, nil
	}

	planBlock, err := spekmarker.FormatPlan(plan.Tasks)
	if err != nil {
		return res, fmt.Errorf("formatting the plan: %w", err)
	}
	// The separate directive goes on the root: the scheduler reads a family's
	// grouping from the root body (scheduler/workbundle.go), so every task
	// gets its own PR (hivecommons/hive#23697).
	parentBody := featureCredited(plan.RFC.Body + "\n\n" + planBlock + "\n\n" + github.BundleDirectiveMarker(github.BundleDirectiveSeparate) + "\n\n---\n" + note)
	parent, found, err := s.reuseSessionFeatureParent(ctx, gh, repo, title, plan, parentBody, entry)
	if err != nil {
		return res, err
	}
	if !found {
		if parent, err = s.publishSessionIssue(ctx, gh, repo, title, parentBody, entry, labels); err != nil {
			return res, fmt.Errorf("filing the feature issue: %w", err)
		}
	}
	res.RFC = &parent

	ordered := spekmarker.OrderPlanTasks(plan.Tasks)
	// Whatever was filed, even when a later child fails, is listed on the
	// parent so the checklist ticker can tick it (hivecommons/hive#23696).
	defer func() { s.listSessionFeatureChildren(ctx, gh, repo, title, parent, plan.Tasks, ordered, res.Children) }()
	byID := make(map[string]int, len(ordered))
	for i, task := range ordered {
		byID[task.ID] = i
	}
	blob := featureChildMarker(plan.RFC.Body)
	for i, task := range ordered {
		// ordered puts every task after the tasks it depends on, so its
		// blockers are already filed.
		var blockers []int
		for _, dep := range task.DependsOn {
			if idx, ok := byID[dep]; ok && idx < i {
				blockers = append(blockers, idx)
			}
		}
		childLabels := labels
		if len(blockers) > 0 {
			// A dependent task is filed held, so it is never offered in the
			// window before its blocked-by links exist (hivecommons/hive#23694).
			childLabels = append(append([]string(nil), labels...), sessionPublishHoldLabel)
		}
		body := featureChildBody(task, parent.Number, blob, note)
		child, err := s.publishSessionIssue(ctx, gh, repo, spekmarker.IssueTitle(task.Title, task.ID), body, entry, childLabels)
		if err != nil {
			return res, fmt.Errorf("filing child issue %d of %d: %w", i+1, len(ordered), err)
		}
		child = s.linkSessionChild(ctx, gh, repo, parent.Number, child)
		child = s.linkSessionChildBlockers(ctx, gh, repo, child, blockers, res.Children)
		res.Children = append(res.Children, child)
	}
	return res, nil
}

// sessionPublishHoldLabel is the label a dependent feature child is filed
// with until its blocked-by links exist; github.HasHoldLabel honours it.
const sessionPublishHoldLabel = "hold"

// linkSessionChildBlockers links child as blocked by each already filed
// child at blockers (indexes into filed) as soon as child exists, before the
// next child is filed (hivecommons/hive#23694). A new child was filed with
// `hold`; it comes off only once every edge exists, so a dependent task is
// never offered before its blockers, and a failed edge leaves it held
// (Held) and reports the failure. Publishing again reuses the same issue
// and links only the edges it is still missing; a reused issue's labels are
// never changed, because its hold cannot be told from one a person added.
func (s *Server) linkSessionChildBlockers(ctx context.Context, gh sessionPublishClient, repo string, child sessionPublishedIssue, blockers []int, filed []sessionPublishedIssue) sessionPublishedIssue {
	if len(blockers) == 0 {
		return child
	}
	have := map[int]bool{}
	complete := true
	if child.Existed {
		numbers, err := gh.IssueBlockedByNumbers(ctx, repo, child.Number)
		if err != nil {
			child.BlockedByErrors = append(child.BlockedByErrors, "reading its blocked-by links: "+redactTokens(err.Error()))
			child.Held = github.HasHoldLabel(child.labels)
			return child
		}
		for _, n := range numbers {
			have[n] = true
		}
	}
	for _, b := range blockers {
		if b < 0 || b >= len(filed) {
			complete = false
			continue
		}
		blocker := filed[b]
		if have[blocker.Number] {
			child.BlockedByLinked = append(child.BlockedByLinked, blocker.Number)
			continue
		}
		if blocker.id <= 0 {
			child.BlockedByErrors = append(child.BlockedByErrors, fmt.Sprintf("#%d: GitHub returned no issue id to link", blocker.Number))
			complete = false
			continue
		}
		if err := gh.AddBlockedBy(ctx, repo, child.Number, blocker.id); err != nil {
			child.BlockedByErrors = append(child.BlockedByErrors, fmt.Sprintf("#%d: %s", blocker.Number, redactTokens(err.Error())))
			complete = false
			continue
		}
		child.BlockedByLinked = append(child.BlockedByLinked, blocker.Number)
	}
	if child.Existed {
		child.Held = github.HasHoldLabel(child.labels)
		return child
	}
	if !complete {
		child.Held = true
		return child
	}
	if err := gh.RemoveLabel(ctx, repo, child.Number, sessionPublishHoldLabel); err != nil { // writeback:solicited the session creator published this feature from the dashboard; release its hold once every blocked-by link exists
		child.BlockedByErrors = append(child.BlockedByErrors, fmt.Sprintf("taking off %s: %s", sessionPublishHoldLabel, redactTokens(err.Error())))
		child.Held = true
	}
	return child
}

// reuseSessionFeatureParent finds the open feature issue an earlier publish
// filed for the plan's artifact, whatever its title is now, before anything
// is filed (hivecommons/hive#23703). An unchanged plan reuses it, so a retry
// completes the same family. A changed plan rewrites it in place while
// nothing is filed beneath it, and is refused (409) once children exist: the
// old tasks are never silently mixed with the new ones. An open RFC for the
// same spec is not turned into a feature issue. found is false when there
// is no such issue.
func (s *Server) reuseSessionFeatureParent(ctx context.Context, gh sessionPublishClient, repo, title string, plan sessionPublishPlan, body, entry string) (sessionPublishedIssue, bool, error) {
	m, ok := spekmarker.Parse(plan.RFC.Body)
	if !ok || !m.IsUmbrella() {
		return sessionPublishedIssue{}, false, nil
	}
	existing, found, err := gh.FindSpekRFCByArtifactID(ctx, repo, m.ArtifactID)
	if err != nil {
		return sessionPublishedIssue{}, false, fmt.Errorf("checking for an existing feature issue for artifact %s: %w", m.ArtifactID, err)
	}
	if !found {
		return sessionPublishedIssue{}, false, nil
	}
	if spekHasRFCPrefix(spekUntaggedTitle(existing.Title)) {
		return sessionPublishedIssue{}, false, fmt.Errorf("%w: RFC #%d for this spec is still open; approve or close it before publishing the spec as a feature", errSessionPublishIdentityConflict, existing.Number)
	}
	existingPlan, hasPlan, parseErr := spekmarker.ParsePlan(existing.Body)
	if parseErr != nil || !hasPlan || !sessionPlansEqual(existingPlan, plan.Tasks, repo) {
		if existing.HasFiledChildren {
			return sessionPublishedIssue{}, false, fmt.Errorf("%w: feature issue #%d already has filed children and the plan has changed; change the plan on #%d or publish the revision as a new spec", errSessionPublishPlanLocked, existing.Number, existing.Number)
		}
		if err := gh.EditSessionPublishRFC(ctx, repo, existing.Number, title, body); err != nil {
			return sessionPublishedIssue{}, false, fmt.Errorf("updating feature issue #%d: %w", existing.Number, err)
		}
	}
	s.postSessionPublishNote(ctx, gh, repo, existing.Number, dashboardActorNoteMarker(dashboardActorKindPublish), entry)
	return sessionPublishedIssue{Number: existing.Number, URL: existing.URL, Existed: true, id: existing.ID}, true, nil
}

// listSessionFeatureChildren writes the children a feature publish filed into
// the new parent's Children checklist as `- [ ] #N — Title`, against the
// parent body as GitHub stored it (hivecommons/hive#23696). children are the
// filed results in the order of ordered. A reused parent is always this
// spec's own (checkSessionPublishReuse, reuseSessionFeatureParent), so a
// retry lists the children it filed too. A failure is logged without failing
// the publish: every child is already filed and linked.
func (s *Server) listSessionFeatureChildren(ctx context.Context, gh sessionPublishClient, repo, title string, parent sessionPublishedIssue, tasks, ordered []spekmarker.PlanTask, children []sessionPublishedIssue) {
	if parent.Number <= 0 {
		return
	}
	filed := map[string]int{}
	for i, child := range children {
		if i < len(ordered) && child.Number > 0 && (!child.Existed || child.Linked) {
			filed[ordered[i].ID] = child.Number
		}
	}
	if len(filed) == 0 {
		return
	}
	warn := func(msg string, err error) {
		if s.logger != nil {
			s.logger.Warn(msg, "repo", repo, "issue", parent.Number, "error", err)
		}
	}
	current, err := gh.ReadIssueSnapshot(ctx, repo, parent.Number)
	if err != nil {
		warn("sessions: publish could not read the feature issue to list its children", err)
		return
	}
	body := github.SpekChildrenChecklist(current.Body, tasks, filed)
	if body == current.Body {
		return
	}
	if err := gh.EditSessionPublishRFC(ctx, repo, parent.Number, title, body); err != nil {
		warn("sessions: publish could not list the children on the feature issue", err)
	}
}

// featureIssueTitle drops an RFC title prefix so a feature issue reads as
// work, not as a design proposal (hivecommons/hive#23578).
func featureIssueTitle(title string) string {
	t := strings.TrimSpace(title)
	for {
		trimmed := strings.TrimSpace(t)
		lower := strings.ToLower(trimmed)
		switch {
		case strings.HasPrefix(lower, "rfc:"):
			t = strings.TrimSpace(trimmed[len("rfc:"):])
		case strings.HasPrefix(lower, "[rfc]"):
			t = strings.TrimSpace(trimmed[len("[rfc]"):])
		case strings.HasPrefix(trimmed, "📝"):
			t = strings.TrimSpace(strings.TrimPrefix(trimmed, "📝"))
		default:
			if t == "" {
				return title
			}
			return t
		}
	}
}

// spekUntaggedTitle is title without the leading `[spektacular]` and task-id
// tags spekmarker.IssueTitle drops, so an already tagged title can be given
// the prefix its kind needs before it is tagged again.
func spekUntaggedTitle(title string) string {
	return strings.TrimSpace(strings.TrimPrefix(spekmarker.IssueTitle(title), "["+spekmarker.TitleTag+"]"))
}

// spekHasRFCPrefix reports whether title (untagged) opens with `RFC:` or
// `[RFC]`, optionally after a 📝, the prefixes the stage engine reads as an
// RFC (github.isRFCTitle).
func spekHasRFCPrefix(title string) bool {
	lower := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(title), "📝")))
	return strings.HasPrefix(lower, "rfc:") || strings.HasPrefix(lower, "[rfc]")
}

// spekFeatureIssueTitle is the title a feature publish files: the work title
// with any RFC prefix dropped, even behind an existing `[spektacular]` tag,
// then tagged once (hivecommons/hive#23706).
func spekFeatureIssueTitle(title string) string {
	return spekmarker.IssueTitle(featureIssueTitle(spekUntaggedTitle(title)))
}

// spekRFCIssueTitle is the title an RFC publish files: tagged once, with an
// `RFC: ` prefix added when the title has none, so an RFC published from a
// session whose hand-over was written as a feature still reads as an RFC
// and is staged for discussion (hivecommons/hive#23706). A title that already
// opens with an RFC prefix is kept as written.
func spekRFCIssueTitle(title string) string {
	rest := spekUntaggedTitle(title)
	if rest == "" || spekHasRFCPrefix(rest) {
		return spekmarker.IssueTitle(title)
	}
	return spekmarker.IssueTitle("RFC: " + rest)
}

// featureSingleIssueBody renders a one-task (or plan-less) feature issue: the
// spec body, the plan block when there is one task, and a child spek:publish
// marker so the issue is claimable work rather than an umbrella.
func featureSingleIssueBody(body string, tasks []spekmarker.PlanTask) (string, error) {
	out := body
	if len(tasks) == 1 {
		block, err := spekmarker.FormatPlan(tasks)
		if err != nil {
			return "", fmt.Errorf("formatting the plan: %w", err)
		}
		out += "\n\n" + block
	}
	marker := featureChildMarker(body)
	if marker == "" {
		return replaceSessionSpekUmbrella(out, ""), nil
	}
	return replaceSessionSpekUmbrella(out, marker), nil
}

// featureChildMarker builds a spek:publish child marker (task= set) from the
// umbrella marker in body, so a feature issue is treated as already-specified
// work instead of a never-claimable umbrella. It returns "" when body carries
// no valid umbrella marker.
func featureChildMarker(body string) string {
	m, ok := spekmarker.Parse(body)
	if !ok || !m.IsUmbrella() {
		return ""
	}
	child := m
	child.Task = "spec"
	child.RFC = ""
	if out, ok := spekmarker.Format(child); ok {
		return out
	}
	return ""
}

// replaceSessionSpekUmbrella replaces the first umbrella spek:publish marker
// in body with replacement (or removes it when replacement is empty).
func replaceSessionSpekUmbrella(body, replacement string) string {
	start, end, _, ok := findSessionSpekMarker(body)
	if !ok {
		return body
	}
	if m, parsed := spekmarker.Parse(body[start:end]); !parsed || !m.IsUmbrella() {
		return body
	}
	return body[:start] + replacement + body[end:]
}

// featureChildBody renders one planned child of a feature issue: its task
// body, its acceptance checklist, a Part of link, the child spek:publish
// marker (task=<id>) and the bundle-separate marker, so every task is its own
// issue and PR.
func featureChildBody(task spekmarker.PlanTask, parentNumber int, blob, note string) string {
	var b strings.Builder
	b.WriteString(task.Body)
	if len(task.Acceptance) > 0 {
		b.WriteString("\n\n### Acceptance\n")
		for _, a := range task.Acceptance {
			b.WriteString("\n- [ ] ")
			b.WriteString(a)
		}
	}
	b.WriteString("\n\nPart of #")
	b.WriteString(strconv.Itoa(parentNumber))
	b.WriteString(".\n\n<!-- hive:bundle separate -->")
	if marker := featureTaskMarker(blob, task.ID); marker != "" {
		b.WriteString("\n\n")
		b.WriteString(marker)
	}
	b.WriteString("\n\n---\n")
	b.WriteString(note)
	return featureCredited(b.String())
}

// featureCredited credits Spektacular on a feature issue the hive generated
// from a published spec, the same producer credit an approved RFC's
// children carry (spekRFCChildBody, hivecommons/hive#23629, #23705). The
// session's own text cannot carry a credit marker: every comment opener in
// it was escaped before this point.
func featureCredited(body string) string {
	return github.WithCredit(body, github.CreditSpektacular)
}

// featureTaskMarker rewrites a child marker's task= to id. It returns ""
// when the marker cannot carry id, never the placeholder task=spec: a child
// must not claim another task's identity (hivecommons/hive#23701).
// crux.ValidateUserSessionPublishPlan refuses such ids before anything is
// filed, so "" only guards against a caller that skipped validation.
func featureTaskMarker(childMarker, id string) string {
	if m, ok := spekmarker.Parse(childMarker); ok {
		m.Task = id
		if out, ok := spekmarker.Format(m); ok {
			return out
		}
	}
	return ""
}
