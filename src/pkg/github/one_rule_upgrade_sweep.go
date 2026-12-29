package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The one-time sweep that brings items parked before the one rule
// (hivecommons/hive#27691) under it. Before the rule the hive wrote
// `needs-human` for dozens of reasons; after it the hive no longer writes
// that label except as its stuck record. The sweep re-evaluates every open
// item that still wears the label and lifts it where the hive itself put it
// there for something the rule does not ask a person about. The lanes then
// take the item up again; one that really cannot be moved comes back as
// stuck, counted as the hive's failure rather than as a question.
//
// It never lifts a label a person applied: the applier is read from the
// item's label events, and an item whose events cannot be read is left alone.

// OneRuleSweepID names the sweep in its report and marker file.
const OneRuleSweepID = "one-rule-upgrade-sweep"

// Issues and pull requests are marked done apart, so a hive that swept its
// issues before pull requests could be swept still gets them swept once
// (hivecommons/hive#27747).
const oneRuleSweepPRMarkerSuffix = "-prs.done"

// The sweep's verdicts, one per item, in its report and audit lines.
const (
	// OneRuleSweepKeptAsk: the item asks one of the five decisions.
	OneRuleSweepKeptAsk = "kept: asks " // + the ask kind
	// OneRuleSweepKeptWait: only a person can do what it waits for.
	OneRuleSweepKeptWait = "kept: waiting for the owner"
	// OneRuleSweepKeptPerson: a person applied the label; it is their hold.
	OneRuleSweepKeptPerson = "kept: a person applied the label"
	// OneRuleSweepKeptUnknown: the label events could not be read.
	OneRuleSweepKeptUnknown = "kept: could not tell who applied the label"
	// OneRuleSweepKeptGuard: the label is what keeps the item out of the
	// merge lanes (a security flag, a pending supersession, the stuck record).
	OneRuleSweepKeptGuard = "kept: the label guards a merge"
	// OneRuleSweepKeptUnread: something about a pull request could not be
	// read (the pull request, its reviews, its checks, the hive's verdicts).
	OneRuleSweepKeptUnread = "kept: could not read the pull request"
	// OneRuleSweepKeptOutside: a pull request by an author the hive may not
	// merge for.
	OneRuleSweepKeptOutside = "kept: an outside author"
	// OneRuleSweepKeptHold: a hold, a decision gate or a trust hold stands.
	OneRuleSweepKeptHold = "kept: a hold stands on it"
	// OneRuleSweepKeptReview: the hive's review left it to a person.
	OneRuleSweepKeptReview = "kept: the review asked for a person"
	// OneRuleSweepReleased: the hive's own label, lifted. In a dry run the
	// same items read OneRuleSweepWouldRelease and nothing is written.
	OneRuleSweepReleased     = "released"
	OneRuleSweepWouldRelease = "would-release"
)

// AuditOneRuleSweep is the audit action of each item the sweep releases.
const AuditOneRuleSweep = "one_rule_upgrade_sweep"

// OneRuleSweepOptions tunes one run.
type OneRuleSweepOptions struct {
	// DryRun writes the report and the audit lines and changes nothing on
	// GitHub. It leaves no marker, so a later real run still happens.
	DryRun bool
	// DataDir holds the marker and the report; "" means the default.
	DataDir string
	Logger  *slog.Logger
	// ReviewArtifactPath is the hive's verdict file; "" means the default.
	ReviewArtifactPath string
	// Records holds what the merge lanes saw; nil means the shared store.
	Records *stagelabels.Store
}

// OneRuleSweepItem is one item's verdict.
type OneRuleSweepItem struct {
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	Type    string `json:"type"`
	Label   string `json:"label"`
	Applier string `json:"applier,omitempty"`
	Verdict string `json:"verdict"`
	// Instead is what the rule says the item is doing once released.
	Instead string `json:"instead,omitempty"`
}

// OneRuleSweepReport is the sweep's record.
type OneRuleSweepReport struct {
	SweepID     string             `json:"sweep_id"`
	GeneratedAt string             `json:"generated_at"`
	DryRun      bool               `json:"dry_run"`
	Examined    int                `json:"examined"`
	ByVerdict   map[string]int     `json:"by_verdict"`
	Items       []OneRuleSweepItem `json:"items"`
	Errors      []string           `json:"errors,omitempty"`
}

// SweepOneRuleUpgrade runs the sweep once per data directory, for issues and
// for pull requests. It returns nil when the markers say both already ran.
func (c *Client) SweepOneRuleUpgrade(ctx context.Context, opts OneRuleSweepOptions) (*OneRuleSweepReport, error) {
	if c == nil || c.client == nil {
		return nil, ErrNoGitHubClient
	}
	dataDir := strings.TrimSpace(opts.DataDir)
	if dataDir == "" {
		dataDir = defaultHiveHoldMigrationDataDir
	}
	markers := map[string]string{
		"issue": filepath.Join(dataDir, OneRuleSweepID+".done"),
		"pr":    filepath.Join(dataDir, OneRuleSweepID+oneRuleSweepPRMarkerSuffix),
	}
	reportPath := filepath.Join(dataDir, OneRuleSweepID+".json")
	for itemType, path := range markers {
		if _, err := os.Stat(path); err == nil {
			delete(markers, itemType)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	if len(markers) == 0 {
		return nil, nil
	}
	logger := opts.Logger
	if logger == nil {
		logger = c.logger
	}
	if logger == nil {
		logger = slog.Default()
	}
	report := &OneRuleSweepReport{
		SweepID:     OneRuleSweepID,
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		DryRun:      opts.DryRun,
		ByVerdict:   map[string]int{},
	}
	items, err := c.openItemsWithLabel(ctx, issueNeedsHumanLabel)
	if err != nil {
		report.Errors = append(report.Errors, err.Error())
	}
	settings := c.OneRuleSettings()
	for _, item := range items {
		if _, due := markers[item.Type]; !due {
			continue
		}
		report.Examined++
		entry := c.sweepOneRuleItem(ctx, settings, item, opts, report)
		report.Items = append(report.Items, entry)
		report.ByVerdict[entry.Verdict]++
		if entry.Verdict == OneRuleSweepReleased || entry.Verdict == OneRuleSweepWouldRelease {
			logger.Info("one rule upgrade sweep", "repo", entry.Repo, "number", entry.Number, "label", entry.Label, "applier", entry.Applier, "verdict", entry.Verdict, "instead", entry.Instead)
			if h := c.oneRuleHooks(); h.Audit != nil {
				h.Audit(AuditRecord{
					Action: AuditOneRuleSweep,
					Detail: entry.Verdict + " label=" + entry.Label + " applied_by=" + entry.Applier + " instead=" + entry.Instead,
					Repo:   entry.Repo,
					Target: entry.Number,
				})
			}
		}
	}
	if err := writeOneRuleSweepReport(reportPath, report); err != nil {
		return report, err
	}
	logger.Info("one rule upgrade sweep finished", "dry_run", opts.DryRun, "examined", report.Examined, "by_verdict", report.ByVerdict, "errors", len(report.Errors), "report", reportPath)
	if opts.DryRun {
		return report, nil
	}
	if len(report.Errors) > 0 {
		return report, fmt.Errorf("one rule upgrade sweep: %d error(s); it retries at the next start; see %s", len(report.Errors), reportPath)
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return report, err
	}
	for _, path := range markers {
		if err := os.WriteFile(path, []byte(report.GeneratedAt+"\n"), 0o600); err != nil {
			return report, err
		}
	}
	return report, nil
}

func (c *Client) sweepOneRuleItem(ctx context.Context, settings askpolicy.Settings, item HiveHoldMigrationItem, opts OneRuleSweepOptions, report *OneRuleSweepReport) OneRuleSweepItem {
	entry := OneRuleSweepItem{Repo: item.Repo, Number: item.Number, Type: item.Type, Label: issueNeedsHumanLabel}
	owner, name := c.splitRepo(item.Repo)
	applied := c.needsHumanOutcome(ctx, owner, name, item.Number, nil)
	entry.Applier = applied.actor
	switch applied.applier {
	case stageengine.NeedsHumanApplierHive:
	case stageengine.NeedsHumanApplierPerson:
		entry.Verdict = OneRuleSweepKeptPerson
		return entry
	default:
		entry.Verdict = OneRuleSweepKeptUnknown
		return entry
	}
	if sweepLabelGuardsMerge(c, item) {
		entry.Verdict = OneRuleSweepKeptGuard
		return entry
	}
	// A park a person made through the hive (a maintainer's command, which
	// the hive's own account carries out) is that person's, though the label
	// event names the hive. An item a person has steered with a command is
	// kept; one whose comments cannot be read is kept too.
	comments, err := c.listIssueComments(ctx, owner, name, item.Number)
	if err != nil {
		entry.Verdict = OneRuleSweepKeptUnknown
		return entry
	}
	for _, cm := range comments {
		if cm != nil && !c.isHiveAccount(cm.GetUser()) && personSteered(cm.GetBody()) {
			entry.Verdict = OneRuleSweepKeptPerson
			entry.Applier = safeGetLogin(cm.GetUser())
			return entry
		}
	}
	facts := sweepOneRuleFacts(item)
	if item.Type == "pr" {
		var kept string
		if facts, kept = c.sweepPRFacts(ctx, owner, name, item, comments, opts); kept != "" {
			entry.Verdict = kept
			return entry
		}
	}
	outcome := settings.Resolve(facts, nil)
	switch outcome.State {
	case askpolicy.StateAsks:
		entry.Verdict = OneRuleSweepKeptAsk + string(outcome.Ask.Kind)
		return entry
	case askpolicy.StateOwnerWait:
		entry.Verdict = OneRuleSweepKeptWait
		return entry
	case askpolicy.StateHeld:
		entry.Verdict = OneRuleSweepKeptHold
		return entry
	}
	entry.Instead = outcome.Line()
	if opts.DryRun {
		entry.Verdict = OneRuleSweepWouldRelease
		return entry
	}
	if err := c.RemoveLabel(ctx, item.Repo, item.Number, issueNeedsHumanLabel); err != nil { // writeback:gated the one-time upgrade sweep lifts only the hive's own label
		report.Errors = append(report.Errors, fmt.Sprintf("%s#%d: lifting %s: %v", item.Repo, item.Number, issueNeedsHumanLabel, err))
		entry.Verdict = OneRuleSweepKeptUnknown
		return entry
	}
	entry.Verdict = OneRuleSweepReleased
	return entry
}

// sweepLabelGuardsMerge reports an item on which the hive's label is what
// keeps a pull request out of the merge lanes for a reason the sweep cannot
// re-check: a security flag, a supersession that is not settled, or the stuck
// and adjudicator hand-off records.
func sweepLabelGuardsMerge(c *Client, item HiveHoldMigrationItem) bool {
	for _, label := range item.Labels {
		switch {
		case strings.EqualFold(label, askpolicy.LabelStuck), strings.EqualFold(label, askpolicy.LabelAdjudicating), strings.EqualFold(label, prstage.SupersessionPendingLabel):
			return true
		case c.sentinelAlertLabel() != "" && strings.EqualFold(label, c.sentinelAlertLabel()):
			return true
		}
	}
	return false
}

// personSteered reports a comment in which a person gave the hive a command
// about the item: the park that followed is theirs.
func personSteered(body string) bool {
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(line)), "/hive ") {
			return true
		}
	}
	return false
}

// sweepOneRuleFacts states what a listing shows about a parked issue: the
// options or recommendation its text proposes, and a step it names that only
// the owner can take.
func sweepOneRuleFacts(item HiveHoldMigrationItem) askpolicy.Facts {
	facts := decisionRequestFacts(item.Title, item.Body)
	if _, ok := ParseBlockedOwnerMarker(item.Body); ok {
		facts.OwnerOnlyStep = "the step this issue names"
	}
	return facts
}

func writeOneRuleSweepReport(path string, report *OneRuleSweepReport) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o600)
}
