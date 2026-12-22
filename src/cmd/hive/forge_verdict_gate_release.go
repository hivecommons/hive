package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/writeback"
)

// The verdict-driven release of the forge hold gate
// (hivecommons/hive#25938).
//
// The forge request relay holds every change request it opens with the
// ready-for-review gate label, because the GitHub relay's
// self-authorization, reporter-trust and duplicate-claim checks read GitHub
// data and are not ported (#19681): the label holds the PR in their place
// and a person releases it by removing the label (#19912). On GitHub the
// review that label waits for arrives as the swarm's verdict, and the gates
// the verdict feeds (the review gate, the merge lane) read it straight from
// review-verdicts.json, so an approving verdict unblocks the PR by itself.
// On a forge the label is a persisted stand-in, and nothing removed it: a
// lab reviewer's five-perspective approve (verdict=approve,
// merge_eligible=true) left the PR in the Held bucket forever, holding the
// stage pass (a parked PR has no 050-100 rung) and the automerge sweep
// behind it, until a person deleted the label by hand.
//
// This pass is the missing counterpart: on every eval cycle it lifts the
// gate label from a held forge change request when the recorded verdict for
// exactly its current head is an approve that deems it merge eligible
// (forgePRVerdictAdmitted — the same aggregate the merge gates read), the
// relay itself opened the change request (the record the PR base gate and
// the review-posting contributor guard already trust), and the account that
// opened it also added the label (a person's re-hold is a person's to
// remove, the rule the GitHub level-hold release applies through
// latestLabelEventByApp). The write goes through the change-request labeler
// the PR stage pass uses, so it happens only after a fresh read and only
// when the write-back gate allows the verdict-label kind. Once the label is
// gone the PR leaves Held, the stage pass places it on the 050-100 ladder
// and the automerge sweep merges it with every remaining gate (CI,
// admission) intact.

// forgeVerdictGateOpenedPath is the relay-opened record the release reads
// provenance from; a var so tests can point it at an isolated temp file.
var forgeVerdictGateOpenedPath = forgeRelayOpenedPath

// forgeLabelTimeline is the label-event read the provenance check needs:
// forge.SweepAPI's LabelLastAdded, which on a forge-only hive only the
// Forgejo adapter serves (and only Forgejo reaches the check, via
// ChangeRequestStageLabels).
type forgeLabelTimeline interface {
	LabelLastAdded(ctx context.Context, repo string, number int, label string) (forge.LabelAdd, bool, error)
}

// syncForgeVerdictGateRelease lifts the ready-for-review gate label from
// the held forge change requests whose current head carries an approving,
// merge-eligible recorded verdict. One pass per eval cycle; each PR is
// judged and written independently, and a failure on one PR is logged and
// never stops the others.
func syncForgeVerdictGateRelease(ctx context.Context, cfg *config.Config, result *github.ActionableResult, gate *writeback.Gate, logger *slog.Logger) {
	if result == nil || cfg == nil || gate == nil || len(result.PRs.Held) == 0 {
		return
	}
	if !cfg.AllReposOffGitHub() && !hiveMixesForges(cfg) {
		return
	}
	verdicts, err := review.LoadArtifact("")
	// An absent file is a settled "no verdicts"; an unreadable one is a
	// gap, and a gap must never release a gate (fail closed).
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		logger.Warn("forge verdict gate release: review verdicts unreadable; no gate released this cycle", "error", err)
		return
	}
	for _, pr := range result.PRs.Held {
		releaseForgeVerdictGate(ctx, cfg, gate, verdicts, pr, logger)
	}
}

// releaseForgeVerdictGate lifts the gate label from one held change request
// when every guard passes; otherwise it leaves the PR untouched. The guards,
// cheapest first: the repo is a Forgejo repo the pass may write to (the only
// adapter with a change-request labeler), the PR carries a ready-for-review
// gate label (a PR held by `hold`, decision-needed or the sentinel is not
// this pass's to touch), the recorded verdict for exactly its head is an
// approve that deems it merge eligible, the relay opened the change request
// (the record), and the label's latest add event names the account that
// opened the PR. The removal itself happens only after a fresh read and only
// when the write-back gate allows it.
func releaseForgeVerdictGate(ctx context.Context, cfg *config.Config, gate *writeback.Gate, verdicts review.Artifact, pr github.PullRequest, logger *slog.Logger) {
	if !forgePRStageEligible(cfg, pr.Repo) {
		return
	}
	if len(forgeReadyForReviewGateLabels(cfg, pr.Labels)) == 0 {
		return
	}
	if forgePRReviewVerdict(verdicts, pr.Repo, pr.Number, pr.HeadSHA) != forgePRVerdictAdmitted {
		return
	}
	canonical := canonicalManagedRepo(cfg, pr.Repo)
	if canonical == "" {
		return
	}
	opened, err := forgeOpenedChangeRequestByNumber(forgeVerdictGateOpenedPath, forgeOpenedKey(cfg, pr.Repo, pr.Number, ""))
	if err != nil {
		logger.Warn("forge verdict gate release: could not read the relay's change request record; leaving the gate",
			"repo", pr.Repo, "pr", pr.Number, "error", err)
		return
	}
	if !opened {
		// A person's change request, or one opened before the record
		// existed: the gate stays until a person removes it.
		return
	}
	f, err := nonGitHubForgeForRepo(cfg, canonical)
	if err != nil {
		logger.Warn("forge verdict gate release: no forge adapter; leaving the gate",
			"repo", pr.Repo, "pr", pr.Number, "error", err)
		return
	}
	w, ok := f.(forge.ChangeRequestStageLabels)
	if !ok {
		return
	}
	timeline, ok := f.(forgeLabelTimeline)
	if !ok {
		return
	}
	labeler := w.OpenChangeRequestLabeler(func(pf forge.PullFacts) error {
		if pf.CreatedAt.IsZero() {
			return fmt.Errorf("missing creation time for write-back backfill check on %s#%d", canonical, pf.Number)
		}
		// The relay opened this change request (the record above), so the
		// item is the hive's own and the gate judges it as one.
		item := writeback.Item{
			Number:       pf.Number,
			IsPR:         true,
			Author:       pf.Author,
			Labels:       pf.Labels,
			CreatedAt:    pf.CreatedAt,
			HiveAuthored: true,
		}
		d := gate.AllowedPreview(canonical, item, writeback.KindVerdictLabel,
			"release the ready-for-review gate label the approving verdict satisfies")
		if !d.Allowed {
			return fmt.Errorf("%w: %s", writeback.ErrSuppressed, d.Reason)
		}
		return nil
	})
	owner, name, hasOwner := strings.Cut(canonical, "/")
	if !hasOwner {
		owner, name = cfg.Project.Org, canonical
	}
	// The fresh read the labeler's own contract demands before any write;
	// it also re-settles the label set, so a label removed since the
	// enumeration is no longer written.
	fresh, err := labeler.Labels(ctx, owner, name, pr.Number)
	if err != nil {
		logger.Warn("forge verdict gate release: fresh read failed; leaving the gate",
			"repo", pr.Repo, "pr", pr.Number, "error", err)
		return
	}
	release := forgeReadyForReviewGateLabels(cfg, fresh)
	if len(release) == 0 {
		return
	}
	for _, label := range release {
		// The provenance check the GitHub level-hold release makes through
		// the App bot's label event: only the account that opened the
		// change request (and so applied the gate at open) may have added
		// the label. Anything else — a person's re-hold — is final here.
		add, ok, err := timeline.LabelLastAdded(ctx, canonical, pr.Number, label)
		if err != nil {
			logger.Warn("forge verdict gate release: could not read the label timeline; leaving the gate",
				"repo", pr.Repo, "pr", pr.Number, "label", label, "error", err)
			return
		}
		if !ok || !strings.EqualFold(strings.TrimSpace(add.Login), strings.TrimSpace(pr.Author)) {
			return
		}
	}
	for _, label := range release {
		if err := labeler.RemoveLabel(ctx, owner, name, pr.Number, label); err != nil { // writeback:gated
			if errors.Is(err, writeback.ErrSuppressed) {
				logger.Info("forge verdict gate release: write-back gate refused; leaving the gate",
					"repo", pr.Repo, "pr", pr.Number, "label", label)
				continue
			}
			logger.Warn("forge verdict gate release: label not removed",
				"repo", pr.Repo, "pr", pr.Number, "label", label, "error", err)
			continue
		}
		logger.Info("forge verdict gate release: approving verdict released the ready-for-review gate",
			"repo", pr.Repo, "pr", pr.Number, "head", pr.HeadSHA, "label", label)
	}
}

// forgeReadyForReviewGateLabels returns the spellings of the ready-for-review
// gate label that labels carries: the configured name and the default, the
// same tolerance forgeSweepBlockingLabels applies, so a label applied under
// a pre-rename name still releases. The label strings are returned as they
// appear in labels, because the forge's label removal resolves the label by
// its exact name.
func forgeReadyForReviewGateLabels(cfg *config.Config, labels []string) []string {
	if len(labels) == 0 {
		return nil
	}
	candidates := []string{github.DefaultReadyForReviewLabel}
	if cfg != nil {
		candidates = append(candidates, cfg.Governor.Labels.ReadyForReviewLabelOrDefault())
	}
	var matched []string
	for _, label := range labels {
		label = strings.TrimSpace(label)
		if label == "" {
			continue
		}
		for _, candidate := range candidates {
			if strings.EqualFold(label, candidate) {
				matched = append(matched, label)
				break
			}
		}
	}
	return matched
}
