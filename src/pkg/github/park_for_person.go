package github

import (
	"context"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The park gate: the only way the hive puts an item on a person
// (hivecommons/hive#27691). A producer that thinks a person is needed states
// its facts in a ParkIntent and calls ParkForPerson; the rule (pkg/askpolicy)
// answers. Nothing else may write a label that parks an item on a person:
// Client.AddLabels drops such a label when the write does not carry the
// gate's grant (admitParkLabels), so a producer that was missed cannot park
// either. pkg/askpolicy's guard test keeps new call sites out.
//
// The stage labels (stage/045-needs-decision, stage/085-needs-decision) are
// not gated here: their one writer is the stage engine, which copies a stage
// it derived from the lane reasons the rule classifies (askpolicy.ReasonParksPR)
// and from the park facts a producer records only after the gate admitted it.

// Audit actions the gate records.
const (
	// AuditParkRefused: the rule did not admit a park; the detail names the
	// producer and what the item is doing instead.
	AuditParkRefused = "one_rule_park_refused"
	// AuditParkWouldRefuse: the same in report mode, where nothing is refused.
	AuditParkWouldRefuse = "one_rule_park_would_refuse"
	// AuditParkStuck: the item entered the stuck state.
	AuditParkStuck = "one_rule_stuck"
	// AuditParkHandedOff: the item was handed to the adjudicator, which has
	// not ruled yet.
	AuditParkHandedOff = "one_rule_handed_to_adjudicator"
	// AuditParkLabelDropped: a park label arrived at AddLabels without a
	// grant and was not written.
	AuditParkLabelDropped = "one_rule_park_label_dropped"
)

// parkAuditEvery is how often the gate repeats the same audit line for the
// same item and producer: a producer the rule refuses asks again every pass.
const parkAuditEvery = 6 * time.Hour

// parkSeenMax bounds the gate's dedupe memory.
const parkSeenMax = 4096

// OneRuleHooks wires the park gate to the hive's configuration.
type OneRuleHooks struct {
	// Mode returns decisions.one_rule.mode (config.OneRuleMode*). nil, or a
	// client the hooks were never set on, means off: every park is written as
	// before.
	Mode func() string
	// Settings returns the rule's settings; nil means the defaults.
	Settings func() askpolicy.Settings
	// Audit receives one record per refusal, deduped per item and producer.
	Audit func(AuditRecord)
	// Stuck is called once per item when it enters the stuck state, so the
	// owner is told once and the state is never silent.
	Stuck func(repo string, number int, stuck askpolicy.Stuck)
	// Adjudicates reports whether an adjudicator can rule on the hive's pull
	// requests in repo. nil means none can.
	Adjudicates func(repo string) bool
}

// SetOneRule installs the park gate's hooks.
func (c *Client) SetOneRule(h OneRuleHooks) {
	if c == nil {
		return
	}
	c.oneRuleMu.Lock()
	defer c.oneRuleMu.Unlock()
	c.oneRule = h
}

func (c *Client) oneRuleHooks() OneRuleHooks {
	if c == nil {
		return OneRuleHooks{}
	}
	c.oneRuleMu.Lock()
	defer c.oneRuleMu.Unlock()
	return c.oneRule
}

// OneRuleMode is the mode the park gate runs in.
func (c *Client) OneRuleMode() string {
	h := c.oneRuleHooks()
	if h.Mode == nil {
		return config.OneRuleModeOff
	}
	return h.Mode()
}

// OneRuleSettings is the rule's settings as this client reads them.
func (c *Client) OneRuleSettings() askpolicy.Settings {
	h := c.oneRuleHooks()
	if h.Settings == nil {
		return askpolicy.DefaultSettings()
	}
	return h.Settings()
}

// ParkIntent is what a producer states when it thinks a person is needed
// (askpolicy.Intent).
type ParkIntent = askpolicy.Intent

// ParkForPerson asks the rule whether repo#number may be parked on a person.
// When admitted is true the returned context carries the grant: pass it to
// the label and comment writes that make the park. When false the caller
// writes nothing and leaves the item to the step outcome names.
//
// Admitted: an ask (one of the five decisions), a plain "Waiting for you",
// and the stuck state, which keeps the producer's label as the signal every
// lane already honours and adds askpolicy.LabelStuck so the row reads it as
// the hive's failure and not as a question. Not admitted: everything the
// hive does itself, and an issue the hive's own open pull request already
// closes (hivecommons/hive#27696): the item moves on that pull request.
func (c *Client) ParkForPerson(ctx context.Context, repo string, number int, intent ParkIntent) (granted context.Context, outcome askpolicy.Outcome, admitted bool) {
	mode := c.OneRuleMode()
	settings := c.OneRuleSettings()
	outcome = settings.Resolve(intent.Facts, intent.Tried)
	if mode != config.OneRuleModeOff && ownOpenPRAnswers(intent.Facts, outcome) {
		if pr := c.ownOpenPRClosing(ctx, repo, number); pr > 0 {
			facts := intent.Facts
			facts.OwnOpenPR = pr
			outcome = settings.Resolve(facts, intent.Tried)
		}
	}
	grant := askpolicy.Grant{Ask: outcome.Ask, Source: askpolicy.GrantSourceRule}
	if mode == config.OneRuleModeOff {
		return askpolicy.WithGrant(ctx, grant), outcome, true
	}
	switch outcome.State {
	case askpolicy.StateAsks, askpolicy.StateOwnerWait:
		return askpolicy.WithGrant(ctx, grant), outcome, true
	case askpolicy.StateStuck:
		granted = askpolicy.WithGrant(ctx, grant)
		if mode == config.OneRuleModeEnforce {
			c.markStuck(granted, repo, number, intent.Producer, outcome)
		}
		return granted, outcome, true
	case askpolicy.StateMoving:
		// The hand-off to the adjudicator is made with the same label every
		// lane, the adjudicator's included, already reads: the item leaves
		// the workers' queue and the adjudicator takes it first. It is stuck
		// only once a ruling leaves it there, or at once when no adjudicator
		// can rule on it (hivecommons/hive#27747).
		if outcome.Step != nil && outcome.Step.Kind == askpolicy.StepEscalate {
			granted = askpolicy.WithGrant(ctx, grant)
			if mode == config.OneRuleModeEnforce {
				if c.adjudicatorCanRule(repo, intent.Facts) {
					c.markHandedOff(granted, repo, number, intent.Producer)
				} else {
					stuck := outcome
					stuck.Stuck = &askpolicy.Stuck{Obstacle: outcome.Step.Why}
					c.markStuck(granted, repo, number, intent.Producer, stuck)
				}
			}
			return granted, outcome, true
		}
	}
	detail := "producer=" + intent.Producer + " state=" + string(outcome.State) + " instead=" + strconv.Quote(outcome.Line())
	if mode == config.OneRuleModeReport {
		c.parkAudit(AuditParkWouldRefuse, repo, number, intent.Producer, detail)
		return askpolicy.WithGrant(ctx, grant), outcome, true
	}
	c.parkAudit(AuditParkRefused, repo, number, intent.Producer, detail)
	return ctx, outcome, false
}

// ownOpenPRAnswers reports whether the hive's own open pull request on the
// same issue would take the place of this park: a choice, the hand-off to the
// adjudicator, or the stuck state of an issue. Triage, a plain wait for the
// owner and every ask on a pull request stand whatever else is open.
func ownOpenPRAnswers(f askpolicy.Facts, o askpolicy.Outcome) bool {
	if f.Kind != askpolicy.KindIssue {
		return false
	}
	switch o.State {
	case askpolicy.StateAsks:
		return o.Ask != nil && o.Ask.Kind == askpolicy.AskIssueChoice
	case askpolicy.StateStuck:
		return true
	case askpolicy.StateMoving:
		return o.Step != nil && o.Step.Kind == askpolicy.StepEscalate
	}
	return false
}

// ownOpenPRClosing returns the hive's own open pull request that closes
// repo#number and can still be continued, the lowest number first, or 0. A
// draft counts: the hive opens its pull requests as drafts on a draft-first
// repository. A `Refs` mention does not, since such a pull request leaves part
// of the issue open. A listing that fails answers 0, so the park goes ahead.
func (c *Client) ownOpenPRClosing(ctx context.Context, repo string, number int) int {
	if c == nil || c.client == nil || number <= 0 {
		return 0
	}
	hiveBots := c.hiveBotLogins()
	if len(hiveBots) == 0 {
		return 0
	}
	idx, err := c.openPRIndexFor(ctx, repo)
	if err != nil {
		if c.logger != nil {
			c.logger.Info("one rule: could not look for the hive's own open pull request; the park is not held back", "repo", repo, "number", number, "error", err)
		}
		return 0
	}
	owner, name := c.splitRepo(repo)
	found := 0
	for _, pr := range idx.prs {
		if pr == nil || !isHiveBotLogin(hiveBots, pr.GetUser().GetLogin()) || c.ownPRStopLabel(pr) != "" {
			continue
		}
		if closingIssueRefs(pr.GetBody(), owner, name)[number] && (found == 0 || pr.GetNumber() < found) {
			found = pr.GetNumber()
		}
	}
	return found
}

// WithParkIntent states a producer's facts in the context of a label write
// that reaches the client through a wrapper (a forge writer, a router) and
// so cannot call ParkForPerson itself. Client.AddLabels asks the gate with
// them and writes the park label only when the rule admits it.
func WithParkIntent(ctx context.Context, intent ParkIntent) context.Context {
	return askpolicy.WithIntent(ctx, intent)
}

func parkIntentFrom(ctx context.Context) (ParkIntent, bool) {
	return askpolicy.IntentFrom(ctx)
}

// PersonParkContext marks a write as a person's own request to park an item
// (a maintainer's command, a dashboard button): it is that person's hold and
// the rule is not asked.
func PersonParkContext(ctx context.Context) context.Context {
	return askpolicy.WithGrant(ctx, askpolicy.Grant{Source: askpolicy.GrantSourcePerson})
}

// MigrationParkContext marks a write that re-spells a park already standing.
func MigrationParkContext(ctx context.Context) context.Context {
	return askpolicy.WithGrant(ctx, askpolicy.Grant{Source: askpolicy.GrantSourceMigration})
}

// markStuck records the stuck state on the item and tells the owner once. The
// label is the record of what was announced (hivecommons/hive#27747): a
// restart forgets the memory in front of it, never the label.
func (c *Client) markStuck(ctx context.Context, repo string, number int, producer string, outcome askpolicy.Outcome) {
	if outcome.Stuck == nil || !c.parkFirstSight("stuck", c.fullRepoName(repo), number, "") {
		return
	}
	if c.wearsLabel(ctx, repo, number, askpolicy.LabelStuck) {
		return
	}
	if err := c.AddLabels(ctx, repo, number, []string{askpolicy.LabelStuck}); err != nil && c.logger != nil { // writeback:gated the gate's own stuck record
		c.logger.Warn("one rule: could not label a stuck item", "repo", repo, "number", number, "error", err)
	}
	c.parkAudit(AuditParkStuck, repo, number, producer, "producer="+producer+" "+outcome.Stuck.Line())
	if h := c.oneRuleHooks(); h.Stuck != nil {
		h.Stuck(repo, number, *outcome.Stuck)
	}
}

// adjudicatorCanRule reports whether the adjudicator will look at this item:
// it rules on the hive's own pull requests only.
func (c *Client) adjudicatorCanRule(repo string, f askpolicy.Facts) bool {
	h := c.oneRuleHooks()
	return f.Kind == askpolicy.KindPR && f.Author == askpolicy.TrustHive && h.Adjudicates != nil && h.Adjudicates(c.fullRepoName(repo))
}

// markHandedOff records the hand-off to the adjudicator. Nobody is told: the
// item is not stuck until the adjudicator leaves it where it is
// (SweepAdjudicationHandOffs).
func (c *Client) markHandedOff(ctx context.Context, repo string, number int, producer string) {
	if c.wearsLabel(ctx, repo, number, askpolicy.LabelStuck) || c.wearsLabel(ctx, repo, number, askpolicy.LabelAdjudicating) {
		return
	}
	if err := c.AddLabels(ctx, repo, number, []string{askpolicy.LabelAdjudicating}); err != nil && c.logger != nil { // writeback:gated the gate's own hand-off record
		c.logger.Warn("one rule: could not record the hand-off to the adjudicator", "repo", repo, "number", number, "error", err)
	}
	c.parkAudit(AuditParkHandedOff, repo, number, producer, "producer="+producer)
}

// wearsLabel reports whether the item already carries the gate's record. A
// read that fails answers no, so a new stuck item is never silent.
func (c *Client) wearsLabel(ctx context.Context, repo string, number int, want string) bool {
	if c.client == nil {
		return false
	}
	owner, name := c.splitRepo(repo)
	labels, _, err := c.client.Issues.ListLabelsByIssue(ctx, owner, name, number, &gh.ListOptions{PerPage: 100})
	if err != nil {
		return false
	}
	for _, label := range labels {
		if strings.EqualFold(label.GetName(), want) {
			return true
		}
	}
	return false
}

// forgetStuck drops the memory of an announced stuck state, so an item that
// gets stuck again after its record is lifted is announced again.
func (c *Client) forgetStuck(repo string, number int) {
	key := parkSeenKey("stuck", c.fullRepoName(repo), number, "")
	c.oneRuleMu.Lock()
	defer c.oneRuleMu.Unlock()
	delete(c.oneRuleSeen, key)
}

// admitParkLabels is the choke point inside AddLabels: in enforce mode a
// label that parks the item on a person is dropped unless the write carries
// the gate's grant. Stage labels pass (see the file comment).
func (c *Client) admitParkLabels(ctx context.Context, repo string, number int, labels []string) []string {
	if c == nil {
		return labels
	}
	mode := c.OneRuleMode()
	if mode == config.OneRuleModeOff {
		return labels
	}
	if _, ok := askpolicy.GrantFrom(ctx); ok {
		return labels
	}
	intent, declared := parkIntentFrom(ctx)
	var kept, dropped []string
	for _, label := range labels {
		if !stagelabels.IsStageLabel(label) && c.isParkingLabel(label) && !strings.EqualFold(strings.TrimSpace(label), issueBlockedLabel) {
			dropped = append(dropped, label)
			continue
		}
		kept = append(kept, label)
	}
	if len(dropped) == 0 {
		return labels
	}
	if declared {
		// ParkForPerson records its own refusal.
		if _, _, admitted := c.ParkForPerson(ctx, repo, number, intent); admitted {
			return labels
		}
		return kept
	}
	detail := "labels=" + strings.Join(dropped, ",") + " (no grant from the park gate)"
	if mode == config.OneRuleModeReport {
		c.parkAudit(AuditParkWouldRefuse, repo, number, "add-labels", detail)
		return labels
	}
	c.parkAudit(AuditParkLabelDropped, repo, number, "add-labels", detail)
	if c.logger != nil {
		c.logger.Warn("one rule: park label not written, the write did not come through ParkForPerson", "repo", repo, "number", number, "labels", strings.Join(dropped, ","))
	}
	return kept
}

// parkSeenKey is one entry of the gate's dedupe memory.
func parkSeenKey(kind, repo string, number int, producer string) string {
	return kind + "|" + strings.ToLower(repo) + "#" + strconv.Itoa(number) + "|" + producer
}

// parkFirstSight reports whether this (kind, item, producer) was not seen
// within parkAuditEvery, and remembers it.
func (c *Client) parkFirstSight(kind, repo string, number int, producer string) bool {
	if c == nil {
		return false
	}
	key := parkSeenKey(kind, repo, number, producer)
	now := time.Now()
	c.oneRuleMu.Lock()
	defer c.oneRuleMu.Unlock()
	if c.oneRuleSeen == nil {
		c.oneRuleSeen = map[string]time.Time{}
	}
	if at, ok := c.oneRuleSeen[key]; ok && now.Sub(at) < parkAuditEvery {
		return false
	}
	if len(c.oneRuleSeen) >= parkSeenMax {
		for k, at := range c.oneRuleSeen {
			if now.Sub(at) >= parkAuditEvery {
				delete(c.oneRuleSeen, k)
			}
		}
		if len(c.oneRuleSeen) >= parkSeenMax {
			c.oneRuleSeen = map[string]time.Time{}
		}
	}
	c.oneRuleSeen[key] = now
	return true
}

func (c *Client) parkAudit(action, repo string, number int, producer, detail string) {
	if !c.parkFirstSight(action, repo, number, producer) {
		return
	}
	if h := c.oneRuleHooks(); h.Audit != nil {
		h.Audit(AuditRecord{Action: action, Detail: detail, Repo: repo, Target: number})
	}
}

// liftStuckWith removes the gate's records when the label that kept the item
// out of the lanes is lifted: the park is over, so the item is neither the
// hive's failure on record nor the adjudicator's. Best effort; a record left
// behind is removed by the next sweep or reads as nothing (the row needs both
// labels to read stuck).
func (c *Client) liftStuckWith(ctx context.Context, repo string, number int, lifted string) {
	if c == nil || c.OneRuleMode() == config.OneRuleModeOff || !strings.EqualFold(strings.TrimSpace(lifted), issueNeedsHumanLabel) {
		return
	}
	for _, record := range []string{askpolicy.LabelStuck, askpolicy.LabelAdjudicating} {
		if err := c.removeLabelObserved(ctx, repo, number, record, ""); err != nil && c.logger != nil { // writeback:gated the gate's own records, lifted with the park
			c.logger.Warn("one rule: could not lift the gate's record", "repo", repo, "number", number, "label", record, "error", err)
		}
	}
	c.forgetStuck(repo, number)
}
