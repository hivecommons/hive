package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/fleetreport"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/hivestate"
	"github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/nous"
)

// Self-report publisher (hivecommons/hive#11868). Each governor cycle it takes
// the fleetreport.Result the dashboard attached to /api/status and decides,
// per report, whether to write upstream:
//
//   - dry-run → nothing (preview stays on the dashboard);
//   - Nous observations → the hub relay only; the spoke GitHub client is never used;
//   - the API budget is not normal → defer ordinary reports (observations still relay);
//   - fingerprint already written by this hive → at most one "also seen"
//     comment per 24h, otherwise skip;
//   - fingerprint closed upstream inside the 7-day cooldown → record and skip
//     (known / fixed pending rollout);
//   - otherwise join an existing issue (fingerprint, hive/selfreport+class,
//     or class keywords) or create one, subject to the per-day cap and the
//     1h gap between NEW filings of different classes;
//   - a 403/404 from the report repo → relay to the hub, which files under
//     the App identity.
//
// Cleared runtime conditions get a single "cleared on <hive>" comment; the
// issue is never auto-closed. A transient failure of that comment is retried
// with backoff up to a cap; a permanent one (403/404/410/422) is recorded in
// the state and never retried (#13827).

// selfReportHubRelayPath is the hub ingest the spoke falls back to.
const selfReportHubRelayPath = "/api/selfreport/ingest"
const selfReportObservationClass = "observation"

// selfReportCreateDeferredReason is the hub's answer to a join_only request
// with no existing issue; must match selfReportCreateDeferredReason in pkg/hub.
const selfReportCreateDeferredReason = "create_deferred"

// selfReportFailures remembers the last write failure per (kind, fingerprint)
// so a persistent outage warns once, then logs at Debug until a write
// succeeds or the error changes.
var selfReportFailures = struct {
	sync.Mutex
	last map[string]string
}{last: map[string]string{}}

// logSelfReportFailure warns the first time a (kind, fingerprint) fails with
// a given error and logs at Debug on repeats.
func logSelfReportFailure(logger *slog.Logger, msg, fingerprint string, err error, attrs ...any) {
	key := msg + "|" + fingerprint
	selfReportFailures.Lock()
	repeat := selfReportFailures.last[key] == err.Error()
	selfReportFailures.last[key] = err.Error()
	selfReportFailures.Unlock()
	attrs = append([]any{"fingerprint", fingerprint}, append(attrs, "error", err)...)
	if repeat {
		logger.Debug(msg+" (repeat)", attrs...)
		return
	}
	logger.Warn(msg, attrs...)
}

// clearSelfReportFailure re-arms the warning after a successful write.
func clearSelfReportFailure(msg, fingerprint string) {
	selfReportFailures.Lock()
	delete(selfReportFailures.last, msg+"|"+fingerprint)
	selfReportFailures.Unlock()
}

const (
	selfReportWriteFailedMsg   = "fleet report: upstream write failed"
	selfReportClearedFailedMsg = "fleet report: cleared comment failed"
	selfReportLookupFailedMsg  = "fleet report: recovery lookup failed"
)

// Retry pacing for a report's own upstream write (#21807), shared with the
// same fingerprint's recovery lookup (#27475). The governor runs
// the publisher every cycle; without pacing a hub or GitHub outage
// re-attempts every pending report on every cycle, and each fingerprint's
// first failure logs a WARN that the log feed keys on the message alone — six
// reports failing once each read as one repeated defect. Back off
// exponentially from selfReportWriteBaseBackoff up to
// selfReportWriteMaxBackoff and keep retrying: unlike a "cleared" comment, a
// report is never given up.
const (
	selfReportWriteBaseBackoff = time.Minute
	selfReportWriteMaxBackoff  = 30 * time.Minute
	// selfReportWriteMaxShift bounds the exponent so the shift cannot
	// overflow for a very long outage.
	selfReportWriteMaxShift = 8
)

// selfReportRelayTimeout bounds one relay POST.
const selfReportRelayTimeout = 20 * time.Second

// selfReportWriter is the GitHub seam the publisher needs; *github.Client
// satisfies it and tests supply a fake.
type selfReportWriter interface {
	EnsureFleetReportWithOptions(ctx context.Context, report fleetreport.Report, opts github.FleetReportOptions) (github.FleetReportResult, error)
	PostFleetReportRecovery(ctx context.Context, issueNumber int, report fleetreport.Report, closeIfOwner bool) error
	PostFleetReportCleared(ctx context.Context, repo string, issueNumber int, body string) error
	PostFleetReportRollup(ctx context.Context, repo string, issueNumber int, report fleetreport.Report) error
	FleetReportIssue(ctx context.Context, fingerprint string) (github.FleetReportResult, bool, error)
}

// selfReportRelay POSTs a report to the hub. nil = no hub.
type selfReportRelay func(ctx context.Context, req selfReportRelayRequest) (selfReportRelayResponse, error)

// selfReportRelayRequest is the wire shape shared with pkg/hub.
type selfReportRelayRequest struct {
	Action      string   `json:"action,omitempty"`
	HiveID      string   `json:"hive_id"`
	Fingerprint string   `json:"fingerprint"`
	Class       string   `json:"class,omitempty"`
	Title       string   `json:"title,omitempty"`
	Body        string   `json:"body"`
	Labels      []string `json:"labels,omitempty"`
	Version     string   `json:"version,omitempty"`
	Repo        string   `json:"repo,omitempty"`
	InstanceID  string   `json:"instance_id,omitempty"`
	Repos       []string `json:"repos,omitempty"`
	// Owners / OwnersHidden name the hive's owner login(s) for the
	// affected block; see fleetreport.Report.
	Owners       []string `json:"owners,omitempty"`
	OwnersHidden bool     `json:"owners_hidden,omitempty"`
	// HiveName / SpokeURL are the hive's display name and dashboard URL
	// for the evidence table and affected block (#13211).
	HiveName    string                          `json:"hive_name,omitempty"`
	SpokeURL    string                          `json:"spoke_url,omitempty"`
	Evidence    fleetreport.Evidence            `json:"evidence"`
	Observation *fleetreport.ObservationFinding `json:"observation,omitempty"`
	// HiveState is the reporting hive's 24 h / 7 d state trends (#12339).
	HiveState *hivestate.Trends `json:"hive_state,omitempty"`
	// JoinOnly: the hub may only join an existing issue for this fingerprint;
	// it must not create one (the spoke's per-hive new-filing cap/gap is
	// exhausted).
	JoinOnly bool `json:"join_only,omitempty"`
}

type selfReportRelayResponse struct {
	OK     bool   `json:"ok"`
	Number int    `json:"number"`
	URL    string `json:"url"`
	Joined bool   `json:"joined"`
	Reason string `json:"reason,omitempty"`
	// ClosedAt is set when the hub found the fingerprint's issue closed and
	// wrote nothing; the spoke records it like a direct closed match.
	ClosedAt time.Time `json:"closed_at,omitempty"`
}

type selfReportPublishDeps struct {
	dryRun    bool
	gh        selfReportWriter
	relay     selfReportRelay
	repo      string
	hiveSlug  string
	version   string
	cluster   string
	limits    fleetreport.FilingLimits
	now       func() time.Time
	tracker   *fleetreport.RuntimeTracker
	budgetOK  func() bool
	hubLinked bool
	// outbox queues reports no writer could deliver; nil disables it.
	outbox       *fleetreport.Outbox
	observations *nous.ObservationLedger
}

func newSelfReportPublishDeps(cfg *config.Config, ghClient *github.Client, dashSrv *dashboard.Server) selfReportPublishDeps {
	version, _ := dashboardBuildInfo()
	d := selfReportPublishDeps{
		dryRun:       true,
		repo:         config.DefaultFleetReportRepo,
		limits:       fleetreport.DefaultFilingLimits,
		now:          time.Now,
		tracker:      fleetreport.DefaultTracker(),
		version:      version,
		cluster:      os.Getenv("HIVE_CLUSTER_ID"),
		observations: nous.NewObservationLedger(nous.DefaultObservationLedgerPath),
		outbox:       fleetreport.NewOutbox(""),
	}
	if ghClient != nil {
		d.gh = ghClient
		d.budgetOK = func() bool {
			mode, _ := ghClient.APIBudgetMode()
			return mode == github.APIBudgetNormal
		}
	}
	if dashSrv != nil {
		d.dryRun = !dashSrv.FleetReportFilesUpstream()
		d.hiveSlug = dashSrv.FleetReportHiveSlug()
		d.hubLinked = dashSrv.FleetReportHubManaged()
	}
	if cfg != nil {
		d.repo = cfg.Governor.FleetReport.EffectiveRepo()
		d.limits = d.limits.WithMaxPerDay(cfg.Governor.FleetReport.EffectiveMaxPerDay())
		if d.hubLinked && strings.TrimSpace(cfg.HubView().URL) != "" {
			d.relay = hubSelfReportRelay(strings.TrimRight(strings.TrimSpace(cfg.HubView().URL), "/"), spoke.SpokeHeartbeatKey)
		}
	}
	return d
}

// dashboardBuildInfo mirrors dashboard.SetFleetReportBuildInfo's inputs.
func dashboardBuildInfo() (string, string) { return reportedVersion(), gitShort }

func publishFleetReportsWith(ctx context.Context, logger *slog.Logger, dashSrv *dashboard.Server, res *fleetreport.Result, deps selfReportPublishDeps) {
	if res == nil || deps.dryRun || dashSrv == nil || (deps.gh == nil && deps.relay == nil) {
		return
	}
	if deps.now == nil {
		deps.now = time.Now
	}
	budgetNormal := true
	if deps.budgetOK != nil {
		budgetNormal = deps.budgetOK()
	}
	hasObservation := false
	for _, report := range res.Reports {
		if isObservationReport(report) {
			hasObservation = true
			break
		}
	}
	if !budgetNormal && !hasObservation {
		logger.Info("fleet report: API budget not normal; deferring self-reports", "reports", len(res.Reports))
		return
	}
	now := deps.now()
	state := dashSrv.FleetReportState()
	var observationRecoveries []nous.RecoveryRequest
	if deps.observations != nil {
		active := make([]nous.ActiveObservation, 0)
		for _, report := range res.Reports {
			if !isObservationReport(report) {
				continue
			}
			before, after := observationBeforeAfter(report)
			open := state.Open[report.Fingerprint]
			issueNumber, issueURL := open.Number, open.URL
			if open.Recovered || !open.ClosedAt.IsZero() {
				issueNumber, issueURL = 0, ""
			}
			active = append(active, nous.ActiveObservation{
				Fingerprint: report.Fingerprint,
				IssueNumber: issueNumber,
				URL:         issueURL,
				Before:      before,
				After:       after,
				Evidence:    report.Body,
			})
		}
		var err error
		observationRecoveries, err = deps.observations.Reconcile(active, now)
		if err != nil {
			logger.Warn("fleet report: observation lifecycle ledger failed", "error", err)
		}
	}
	for _, report := range res.Reports {
		isObservation := isObservationReport(report)
		if !isObservation && !budgetNormal {
			logger.Info("fleet report: API budget not normal; deferring non-observation self-report", "fingerprint", report.Fingerprint)
			continue
		}
		open := state.Open[report.Fingerprint]
		if isObservation && open.Recovered {
			open = fleetreport.OpenIssue{}
		}
		if retry, ok := state.WriteRetries[report.Fingerprint]; ok && !retry.NextAttemptAt.IsZero() && now.Before(retry.NextAttemptAt) {
			// The last write failed; wait out its backoff. The report stays
			// in the tracker, so the retry carries it again.
			continue
		}
		if fleetreport.ClosedSuppressed(open, now, deps.limits) {
			// Still observed on this build while the issue is closed: refresh
			// the suppression so it outlives the build (#14256).
			dashSrv.UpdateFleetReportState(func(st *fleetreport.State) {
				o := st.Open[report.Fingerprint]
				o.ClosedObservedAt = now.UTC()
				st.Open[report.Fingerprint] = o
			})
			continue
		}
		seenAllowed := fleetreport.AllowSeenComment(open, now, deps.limits)
		if open.Number > 0 && !open.PostedAt.IsZero() && !seenAllowed {
			continue
		}

		var write github.FleetReportResult
		var err error
		if isObservation {
			// Observations are hub-owned reports. Never fall back to the
			// spoke's GitHub client, even when it can write another repo.
			if deps.relay == nil {
				err = errSelfReportObservationNoRelay
			} else {
				logger.Info("fleet report: relaying Nous observation to hub", "fingerprint", report.Fingerprint, "kind", report.Class)
				var relayed selfReportRelayResponse
				relayed, err = deps.relay(ctx, selfReportRelayRequest{
					HiveID: deps.hiveSlug, Fingerprint: report.Fingerprint, Class: fleetreport.TriggerObservation,
					Title: report.Title, Body: report.Body, Labels: report.Labels, Version: deps.version,
					Repo: config.DefaultFleetReportRepo, Evidence: firstEvidence(report),
					Observation: report.Observation, HiveState: report.HiveState,
				})
				if err == nil {
					write = github.FleetReportResult{
						Number: relayed.Number, URL: relayed.URL, Created: !relayed.Joined,
						Joined: relayed.Joined, Commented: relayed.Joined,
					}
				}
			}
		} else if report.RollupOf != "" {
			// An ACMM shortfall folding onto this hive's open self-report
			// (#13470): one comment there, no new issue. The target is the
			// self-report's own state entry; without a number there is
			// nothing to comment on yet and the next cycle retries.
			target := state.Open[report.RollupOf]
			if target.Number <= 0 {
				continue
			}
			if deps.gh != nil {
				err = deps.gh.PostFleetReportRollup(ctx, deps.repo, target.Number, report)
			} else if deps.relay != nil {
				// The hub joins by fingerprint; sending the target's makes it
				// comment on the self-report rather than create an issue.
				_, err = deps.relay(ctx, selfReportRelayRequest{
					HiveID: deps.hiveSlug, Fingerprint: report.RollupOf, Class: report.Class, Title: report.Title, Body: report.Body,
					Labels: report.Labels, Version: deps.version, Repo: deps.repo, Evidence: firstEvidence(report), HiveState: report.HiveState,
					InstanceID: report.InstanceID, Repos: report.Repos, Owners: report.Owners, OwnersHidden: report.OwnersHidden,
					HiveName: report.HiveName, SpokeURL: report.SpokeURL,
				})
			} else {
				err = errSelfReportNoDirectWriter
			}
			if err == nil {
				write = github.FleetReportResult{Number: target.Number, URL: target.URL, Joined: true, Commented: true}
			}
		} else {
			opts := github.FleetReportOptions{
				Repo: deps.repo, HiveSlug: deps.hiveSlug, Version: deps.version, Cluster: deps.cluster,
				Now: deps.now, JoinExisting: true, SeenCommentAllowed: seenAllowed, ClosedCooldown: deps.limits.ClosedCooldown,
			}
			// The cap and gap apply to NEW issues only; joining never counts.
			// We cannot know before the search whether this will be a create, so
			// gate the create path with a pre-check and record afterwards.
			allowNew, reason := fleetreport.AllowNewFiling(state, now, deps.limits)
			if deps.gh != nil {
				write, err = deps.gh.EnsureFleetReportWithOptions(ctx, report, withCreateGate(opts, allowNew))
			} else {
				err = errSelfReportNoDirectWriter
			}
			if err != nil && deps.relay != nil && selfReportShouldRelay(err) {
				logger.Info("fleet report: no write access to report repo; relaying to hub", "fingerprint", report.Fingerprint, "error", err)
				var relayed selfReportRelayResponse
				relayed, err = deps.relay(ctx, selfReportRelayRequest{
					HiveID: deps.hiveSlug, Fingerprint: report.Fingerprint, Class: report.Class, Title: report.Title, Body: report.Body,
					Labels: report.Labels, Version: deps.version, Repo: deps.repo, Evidence: firstEvidence(report), HiveState: report.HiveState,
					InstanceID: report.InstanceID, Repos: report.Repos, Owners: report.Owners, OwnersHidden: report.OwnersHidden,
					HiveName: report.HiveName, SpokeURL: report.SpokeURL,
					JoinOnly: !allowNew,
				})
				if err == nil {
					write = github.FleetReportResult{Number: relayed.Number, URL: relayed.URL, Created: !relayed.Joined, Joined: relayed.Joined, Commented: relayed.Joined, ClosedAt: relayed.ClosedAt}
				}
			}
			if err != nil && errors.Is(err, errSelfReportCreateDeferred) {
				logger.Info("fleet report: new filing deferred", "fingerprint", report.Fingerprint, "class", report.Class, "reason", reason)
				dashSrv.UpdateFleetReportState(func(st *fleetreport.State) {
					o := st.Open[report.Fingerprint]
					o.Deferred = reason
					st.Open[report.Fingerprint] = o
				})
				continue
			}
		}
		if err != nil {
			recordSelfReportWriteFailure(logger, dashSrv, report, err, now)
			queueSelfReportOutbox(logger, deps.outbox, report, err, now)
			continue
		}
		clearSelfReportFailure(selfReportWriteFailedMsg, report.Fingerprint)
		dequeueSelfReportOutbox(logger, deps.outbox, report.Fingerprint)
		if !write.ClosedAt.IsZero() {
			logger.Info("fleet report: fingerprint closed upstream; not re-filing", "fingerprint", report.Fingerprint, "issue", write.Number, "closed_at", write.ClosedAt)
			dashSrv.UpdateFleetReportState(func(st *fleetreport.State) {
				o := st.Open[report.Fingerprint]
				o.Number, o.URL, o.ClosedAt, o.ClosedObservedAt = write.Number, write.URL, write.ClosedAt, now.UTC()
				delete(st.WriteRetries, report.Fingerprint)
				st.Open[report.Fingerprint] = o
			})
			continue
		}
		created := write.Created
		dashSrv.UpdateFleetReportState(func(st *fleetreport.State) {
			o := st.Open[report.Fingerprint]
			if isObservation && o.Recovered {
				o = fleetreport.OpenIssue{}
			}
			o.Number, o.URL = write.Number, write.URL
			o.OpenedByHive = o.OpenedByHive || created
			o.Joined = o.Joined || write.Joined
			o.BodyHash = fleetreport.StableBodyHash(report.Body)
			o.PostedAt = now.UTC()
			o.Class, o.Trigger, o.Deferred = report.Class, report.Trigger, ""
			o.RollupOf = report.RollupOf
			o.ClearedAttempts, o.ClearedNextAttemptAt, o.ClearedNotifyFailed = 0, time.Time{}, ""
			delete(st.WriteRetries, report.Fingerprint)
			if len(report.Evidence) > 0 {
				o.Component = report.Evidence[0].Component
			}
			if write.Commented || created {
				o.LastSeenCommentAt = now.UTC()
			}
			st.Open[report.Fingerprint] = o
			if created {
				fleetreport.RecordFiling(st, now)
			}
		})
		if isObservationReport(report) && deps.observations != nil && write.Number > 0 {
			if err := deps.observations.RecordIssue(report.Fingerprint, write.Number, write.URL, now); err != nil {
				logger.Warn("fleet report: observation issue ledger update failed", "fingerprint", report.Fingerprint, "error", err)
			}
		}
		state = dashSrv.FleetReportState()
		logger.Info("fleet report: upstream report recorded", "fingerprint", report.Fingerprint, "class", report.Class, "issue", write.Number, "created", created, "joined", write.Joined, "commented", write.Commented, "body_updated", write.BodyUpdated)
	}

	for _, recovery := range observationRecoveries {
		report := fleetreport.Report{
			Fingerprint: recovery.Fingerprint,
			Trigger:     selfReportObservationClass,
			Class:       selfReportObservationClass,
			Body:        recovery.Comment,
		}
		if _, err := relayObservationRecovery(ctx, deps, report); err != nil {
			logger.Warn("fleet report: observation recovery relay failed", "fingerprint", recovery.Fingerprint, "issue", recovery.IssueNumber, "error", err)
			continue
		}
		if deps.observations != nil {
			if err := deps.observations.MarkClosed(recovery.Fingerprint, now); err != nil {
				logger.Warn("fleet report: observation close ledger update failed", "fingerprint", recovery.Fingerprint, "error", err)
				continue
			}
		}
		dashSrv.MarkFleetReportRecovered(recovery.Fingerprint)
		logger.Info("fleet report: observation recovery recorded", "fingerprint", recovery.Fingerprint, "issue", recovery.IssueNumber)
	}
	for _, report := range res.Recoveries {
		if isObservationReport(report) {
			// Observation recovery is gated by the durable seven-day ledger above.
			continue
		}
		open, ok := state.Open[report.Fingerprint]
		if !ok {
			continue
		}
		if open.Number <= 0 {
			if deps.gh == nil {
				continue
			}
			// The lookup shares the write backoff: a GitHub outage or a
			// suspended App installation fails it on every cycle (#27475).
			retry, retrying := state.WriteRetries[report.Fingerprint]
			if retrying && now.Before(retry.NextAttemptAt) {
				continue
			}
			issue, found, err := deps.gh.FleetReportIssue(ctx, report.Fingerprint)
			if err != nil {
				attempts, next := scheduleSelfReportRetry(dashSrv, report.Fingerprint, now)
				logSelfReportFailure(logger, selfReportLookupFailedMsg, report.Fingerprint, err,
					"attempt", attempts, "next_attempt", next)
				continue
			}
			clearSelfReportFailure(selfReportLookupFailedMsg, report.Fingerprint)
			if retrying {
				dashSrv.UpdateFleetReportState(func(st *fleetreport.State) {
					delete(st.WriteRetries, report.Fingerprint)
				})
			}
			if !found {
				dashSrv.ClearFleetReportOpen(report.Fingerprint)
				continue
			}
			open.Number, open.URL = issue.Number, issue.URL
		}
		if report.Trigger == fleetreport.TriggerRuntimeError {
			// Runtime errors: one "cleared" comment, never a close — a human
			// confirms the fix.
			if deps.gh == nil {
				continue
			}
			hive := deps.hiveSlug
			if hive == "" {
				hive = report.InstanceID
			}
			if open.Recovered || (!open.ClearedNextAttemptAt.IsZero() && now.Before(open.ClearedNextAttemptAt)) {
				continue
			}
			if !fleetreport.AllowClearedComment(open, now, deps.limits) {
				// Closed upstream, or a cleared comment went out inside the
				// gap: the condition is recovered either way, silently.
				dashSrv.MarkFleetReportRecovered(report.Fingerprint)
				continue
			}
			if err := deps.gh.PostFleetReportCleared(ctx, deps.repo, open.Number, fleetreport.ClearedComment(report.Fingerprint, hive, deps.version, now)); err != nil {
				var closed *github.FleetReportClosedError
				if errors.As(err, &closed) {
					logger.Info("fleet report: issue closed upstream; cleared comment withheld", "fingerprint", report.Fingerprint, "issue", open.Number, "closed_at", closed.ClosedAt)
					clearSelfReportFailure(selfReportClearedFailedMsg, report.Fingerprint)
					dashSrv.UpdateFleetReportState(func(st *fleetreport.State) {
						o, ok := st.Open[report.Fingerprint]
						if !ok {
							return
						}
						o.ClosedAt, o.Recovered = closed.ClosedAt, true
						o.ClearedAttempts, o.ClearedNextAttemptAt, o.ClearedNotifyFailed = 0, time.Time{}, ""
						st.Open[report.Fingerprint] = o
					})
					continue
				}
				recordSelfReportClearedFailure(logger, dashSrv, report.Fingerprint, open, err, now)
				continue
			}
			clearSelfReportFailure(selfReportClearedFailedMsg, report.Fingerprint)
			dashSrv.UpdateFleetReportState(func(st *fleetreport.State) {
				o, ok := st.Open[report.Fingerprint]
				if !ok {
					return
				}
				o.ClearedAttempts, o.ClearedNextAttemptAt, o.ClearedNotifyFailed = 0, time.Time{}, ""
				o.ClearedPostedAt = now.UTC()
				st.Open[report.Fingerprint] = o
			})
			dashSrv.MarkFleetReportRecovered(report.Fingerprint)
			logger.Info("fleet report: cleared comment recorded", "fingerprint", report.Fingerprint, "class", report.Class, "issue", open.Number)
			continue
		}
		if deps.gh == nil {
			continue
		}
		if err := deps.gh.PostFleetReportRecovery(ctx, open.Number, report, open.OpenedByHive); err != nil {
			logger.Warn("fleet report: recovery write failed", "fingerprint", report.Fingerprint, "issue", open.Number, "error", err)
			continue
		}
		dashSrv.MarkFleetReportRecovered(report.Fingerprint)
		logger.Info("fleet report: recovery recorded", "fingerprint", report.Fingerprint, "issue", open.Number, "closed", open.OpenedByHive)
	}
	if deps.tracker != nil {
		// Conditions that cleared between cycles without ever being filed have
		// nothing to comment on; drain them so the tracker does not grow.
		_ = deps.tracker.TakeCleared()
	}
}

func isObservationReport(report fleetreport.Report) bool {
	return report.Trigger == fleetreport.TriggerObservation || report.Class == fleetreport.TriggerObservation
}

var (
	errSelfReportCreateDeferred     = errors.New("self-report: new filing deferred by rate limit")
	errSelfReportNoDirectWriter     = errors.New("self-report: no GitHub client")
	errSelfReportObservationNoRelay = errors.New("self-report: observation relay unavailable")
)

// withCreateGate returns opts; when allowNew is false the writer is asked to
// fail the create step with errSelfReportCreateDeferred so joins still work
// while new filings are capped.
func withCreateGate(opts github.FleetReportOptions, allowNew bool) github.FleetReportOptions {
	if !allowNew {
		opts.CreateGate = func() error { return errSelfReportCreateDeferred }
	}
	return opts
}

func firstEvidence(report fleetreport.Report) fleetreport.Evidence {
	if len(report.Evidence) > 0 {
		return report.Evidence[0]
	}
	return fleetreport.Evidence{}
}

func observationBeforeAfter(report fleetreport.Report) (string, string) {
	const seriesPrefix = "| series | `"
	start := strings.Index(report.Body, seriesPrefix)
	if start < 0 {
		return "", ""
	}
	seriesStart := start + len(seriesPrefix)
	seriesEnd := strings.IndexByte(report.Body[seriesStart:], '`')
	if seriesEnd < 0 {
		return "", ""
	}
	var series []float64
	if err := json.Unmarshal([]byte(report.Body[seriesStart:seriesStart+seriesEnd]), &series); err != nil || len(series) < 2 {
		return "", ""
	}
	return fmt.Sprintf("%g", series[0]), fmt.Sprintf("%g", series[len(series)-1])
}

func relayObservationRecovery(ctx context.Context, deps selfReportPublishDeps, report fleetreport.Report) (selfReportRelayResponse, error) {
	if deps.relay == nil {
		return selfReportRelayResponse{}, errSelfReportObservationNoRelay
	}
	return deps.relay(ctx, selfReportRelayRequest{
		Action:      "recover",
		HiveID:      deps.hiveSlug,
		Fingerprint: report.Fingerprint,
		Class:       selfReportObservationClass,
		Body:        report.Body,
		Repo:        config.DefaultFleetReportRepo,
	})
}

// Retry pacing for the runtime "cleared" comment (#13827). A transient
// failure backs off exponentially from selfReportClearedBaseBackoff up to
// selfReportClearedMaxBackoff; after selfReportClearedMaxAttempts failures,
// or on the first permanent error, the comment is given up.
const (
	selfReportClearedMaxAttempts = 6
	selfReportClearedBaseBackoff = time.Minute
	selfReportClearedMaxBackoff  = time.Hour
)

// recordSelfReportWriteFailure persists a failed upstream write and schedules
// the fingerprint's next attempt with exponential backoff (#21807). Unlike a
// cleared comment this never gives up: the report is still a real signal and
// the tracker keeps carrying it. The retry state lives in State.WriteRetries,
// NOT in Open, so a failed write does not look like an issue this hive has
// posted; the success path deletes the entry.
func recordSelfReportWriteFailure(logger *slog.Logger, dashSrv *dashboard.Server, report fleetreport.Report, err error, now time.Time) {
	attempts, next := scheduleSelfReportRetry(dashSrv, report.Fingerprint, now)
	logSelfReportFailure(logger, selfReportWriteFailedMsg, report.Fingerprint, err,
		"class", report.Class, "attempt", attempts, "next_attempt", next)
}

// scheduleSelfReportRetry persists one more failed upstream call for the
// fingerprint and returns the attempt count and the next attempt time.
func scheduleSelfReportRetry(dashSrv *dashboard.Server, fingerprint string, now time.Time) (int, time.Time) {
	attempts := dashSrv.FleetReportState().WriteRetries[fingerprint].Attempts + 1
	shift := attempts - 1
	if shift > selfReportWriteMaxShift {
		shift = selfReportWriteMaxShift
	}
	backoff := selfReportWriteBaseBackoff << shift
	if backoff > selfReportWriteMaxBackoff || backoff <= 0 {
		backoff = selfReportWriteMaxBackoff
	}
	next := now.Add(backoff).UTC()
	dashSrv.UpdateFleetReportState(func(st *fleetreport.State) {
		st.WriteRetries[fingerprint] = fleetreport.WriteRetry{Attempts: attempts, NextAttemptAt: next}
	})
	return attempts, next
}

// queueSelfReportOutbox keeps a report no writer could deliver (the fail-open
// path): it stays on disk for the dashboard and `hivectl selfreport export`
// while the publisher keeps retrying with backoff.
func queueSelfReportOutbox(logger *slog.Logger, outbox *fleetreport.Outbox, report fleetreport.Report, cause error, now time.Time) {
	if outbox == nil {
		return
	}
	if err := outbox.Add(report, cause, now); err != nil {
		logger.Debug("fleet report: outbox write failed", "fingerprint", report.Fingerprint, "error", err)
	}
}

// dequeueSelfReportOutbox drops a delivered report from the outbox.
func dequeueSelfReportOutbox(logger *slog.Logger, outbox *fleetreport.Outbox, fingerprint string) {
	if outbox == nil {
		return
	}
	if err := outbox.Remove(fingerprint); err != nil {
		logger.Debug("fleet report: outbox cleanup failed", "fingerprint", fingerprint, "error", err)
	}
}

// recordSelfReportClearedFailure persists a failed cleared comment in the
// fleet-report state. A permanent error (or the attempt cap) marks the
// fingerprint recovered with ClearedNotifyFailed set, so neither the next
// cycle nor a restart retries it, and warns once. A transient error schedules
// the next attempt with backoff.
func recordSelfReportClearedFailure(logger *slog.Logger, dashSrv *dashboard.Server, fingerprint string, open fleetreport.OpenIssue, err error, now time.Time) {
	attempts := open.ClearedAttempts + 1
	if selfReportClearedPermanent(err) || attempts >= selfReportClearedMaxAttempts {
		clearSelfReportFailure(selfReportClearedFailedMsg, fingerprint)
		dashSrv.UpdateFleetReportState(func(st *fleetreport.State) {
			o, ok := st.Open[fingerprint]
			if !ok {
				return
			}
			o.Recovered = true
			o.ClearedAttempts, o.ClearedNextAttemptAt, o.ClearedNotifyFailed = attempts, time.Time{}, err.Error()
			st.Open[fingerprint] = o
		})
		logger.Warn(selfReportClearedFailedMsg+"; giving up", "fingerprint", fingerprint, "issue", open.Number, "attempts", attempts, "error", err)
		return
	}
	backoff := selfReportClearedBaseBackoff << (attempts - 1)
	if backoff > selfReportClearedMaxBackoff || backoff <= 0 {
		backoff = selfReportClearedMaxBackoff
	}
	next := now.Add(backoff).UTC()
	dashSrv.UpdateFleetReportState(func(st *fleetreport.State) {
		o, ok := st.Open[fingerprint]
		if !ok {
			return
		}
		o.ClearedAttempts, o.ClearedNextAttemptAt = attempts, next
		st.Open[fingerprint] = o
	})
	logSelfReportFailure(logger, selfReportClearedFailedMsg, fingerprint, err, "issue", open.Number, "attempt", attempts, "next_attempt", next)
}

// selfReportClearedPermanent reports whether a cleared-comment failure will
// not go away on retry: GitHub answered 403/404/410/422 (no access, issue
// gone, locked or invalid).
func selfReportClearedPermanent(err error) bool {
	var ghErr *gh.ErrorResponse
	if errors.As(err, &ghErr) && ghErr.Response != nil {
		switch ghErr.Response.StatusCode {
		case http.StatusForbidden, http.StatusNotFound, http.StatusGone, http.StatusUnprocessableEntity:
			return true
		}
		return false
	}
	if errors.Is(err, github.ErrNoGitHubClient) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, s := range []string{": 403 ", ": 404 ", ": 410 ", ": 422 ", "resource not accessible"} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

// selfReportShouldRelay: a 403/404 from the report repo means this hive's
// credential cannot write there (self-hosted PAT scoped to its own repos, or
// the App not installed on the report org). Anything else is a real error.
func selfReportShouldRelay(err error) bool {
	var ghErr *gh.ErrorResponse
	if errors.As(err, &ghErr) && ghErr.Response != nil {
		return ghErr.Response.StatusCode == http.StatusForbidden || ghErr.Response.StatusCode == http.StatusNotFound
	}
	if errors.Is(err, errSelfReportNoDirectWriter) || errors.Is(err, github.ErrNoGitHubClient) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "403") || strings.Contains(msg, "404") || strings.Contains(msg, "resource not accessible")
}

// hubSelfReportRelay builds the relay that POSTs to the hub with the spoke's
// heartbeat bearer, the same credential /api/feedback/ingest accepts.
func hubSelfReportRelay(hubURL string, bearer func() string) selfReportRelay {
	return func(ctx context.Context, req selfReportRelayRequest) (selfReportRelayResponse, error) {
		key := bearer()
		if key == "" {
			return selfReportRelayResponse{}, errors.New("no hub credential configured")
		}
		data, err := json.Marshal(req)
		if err != nil {
			return selfReportRelayResponse{}, err
		}
		ctx, cancel := context.WithTimeout(ctx, selfReportRelayTimeout)
		defer cancel()
		hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, hubURL+selfReportHubRelayPath, bytes.NewReader(data))
		if err != nil {
			return selfReportRelayResponse{}, err
		}
		hreq.Header.Set("Content-Type", "application/json")
		hreq.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(hreq)
		if err != nil {
			return selfReportRelayResponse{}, err
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return selfReportRelayResponse{}, fmt.Errorf("hub answered %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		var out selfReportRelayResponse
		if err := json.Unmarshal(raw, &out); err != nil {
			return selfReportRelayResponse{}, err
		}
		if !out.OK && out.Reason == selfReportCreateDeferredReason {
			return selfReportRelayResponse{}, fmt.Errorf("hub: %w", errSelfReportCreateDeferred)
		}
		if !out.OK && req.Action != "recover" {
			return selfReportRelayResponse{}, errors.New("hub declined the self-report")
		}
		return out, nil
	}
}
