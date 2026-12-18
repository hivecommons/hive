package github

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/effects"
)

// issueWriteAPIErrorNotApplied wraps a definite GitHub refusal of an issue
// comment or label write in effects.NotApplied, so the mutation journal
// records NotApplied and the same logical write retries once the cause is
// fixed (#11556). Ambiguous failures (timeouts, 5xx, transport errors) are
// returned unchanged and stay Unknown.
func issueWriteAPIErrorNotApplied(err error) error {
	if err == nil {
		return nil
	}
	if isDefiniteIssueWriteRefusal(err) {
		return effects.NotApplied(err)
	}
	return err
}

// isDefiniteIssueWriteRefusal reports whether an issue comment / label write
// error is GitHub refusing the request before applying anything: a rate or
// abuse limit, or a 4xx such as 403 "Resource not accessible by integration",
// 404 unknown repo/issue, 410 gone or 422 validation failure.
func isDefiniteIssueWriteRefusal(err error) bool {
	if isRateLimitErr(err) {
		return true
	}
	var ghErr *gh.ErrorResponse
	if !errors.As(err, &ghErr) || ghErr.Response == nil {
		return false
	}
	switch ghErr.Response.StatusCode {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
		http.StatusGone, http.StatusUnprocessableEntity, http.StatusTooManyRequests:
		return true
	}
	return false
}

// settleAmbiguousLabelWrite resolves a label add or remove that GitHub
// answered ambiguously — a 5xx or transport error, not a definite refusal —
// by reading the item's labels back at once. GitHub often applies a label
// write and still answers 500; when the read shows the desired labels already
// hold, the write is applied and the error is dropped. Without this the
// journal recorded the write Unknown, the stage engine reported "effect
// outcome uncertain, reconciliation required", and a claim whose in-progress
// fact took a stale stage label off failed and retried until the
// issue-request watcher self-reported it stuck (hivecommons/hive#22817). A
// read that fails, or shows the write not applied, keeps the original error:
// the request retries as before.
func (c *Client) settleAmbiguousLabelWrite(ctx context.Context, apiErr error, observe func(context.Context) (effects.ExternalState, error)) error {
	if apiErr == nil || isDefiniteIssueWriteRefusal(apiErr) || ctx.Err() != nil {
		return apiErr
	}
	state, err := observe(ctx)
	if err != nil || !state.Applied {
		return apiErr
	}
	if c.logger != nil {
		c.logger.Info("label mutation: ambiguous API error but the item's labels already hold; treating the write as applied",
			slog.String("error", apiErr.Error()))
	}
	return nil
}

// executeIssueWrite runs an issue comment / label write through the mutation
// boundary. A write the journal holds as unresolved (an earlier attempt
// errored ambiguously) is reconciled from the issue's authoritative state via
// observe and replayed once, mirroring reconcileMerge: a write already present
// on GitHub replays as idempotent success, an absent one runs again. When the
// issue cannot be read the original refusal stands (#11556), except that
// unresolved idempotent label writes may expire past DefaultUnresolvedTTL.
// Label writes also revalidate already-applied entries before returning success.
func (c *Client) executeIssueWrite(ctx context.Context, claim effects.Claim, effect func(context.Context) (effects.Result, error), observe func(context.Context) (effects.ExternalState, error)) error {
	if claim.Kind == effects.KindLabelMutation {
		claim.ObserveApplied = observe
	}
	boundary := c.mutationBoundary()
	_, err := effects.Execute(ctx, boundary, claim, effect)
	if !errors.Is(err, effects.ErrNeedsReconciliation) {
		return err
	}
	if claim.Kind == effects.KindLabelMutation {
		_, err = c.reconcileLabelMutation(ctx, claim, effect, err, observe)
		return err
	}
	state, obsErr := observe(ctx)
	if obsErr != nil {
		return fmt.Errorf("%w (reconciliation lookup failed: %v)", err, obsErr)
	}
	if recErr := effects.Reconcile(ctx, boundary, claim, state); recErr != nil {
		return fmt.Errorf("%w (reconciliation failed: %v)", err, recErr)
	}
	c.logger.Info("reconciled unresolved issue write against GitHub",
		slog.String("repo", claim.Repo), slog.String("kind", claim.Kind),
		slog.String("target", claim.Target), slog.Bool("applied", state.Applied))
	if claim.ObserveApplied != nil {
		// The replay revalidates against the state just read rather than
		// reading the issue a second time.
		observed := state
		claim.ObserveApplied = func(context.Context) (effects.ExternalState, error) { return observed, nil }
	}
	_, err = effects.Execute(ctx, boundary, claim, effect)
	return err
}

// observeIssueLabels reports whether the issue's labels already satisfy a
// label write: every label in add is present and remove (when set) is absent.
func (c *Client) observeIssueLabels(ctx context.Context, owner, repo string, number int, add []string, remove string) (effects.ExternalState, error) {
	issue, _, err := c.client.Issues.Get(WithRESTCaller(ctx, "hive:reconcile_label_mutation"), owner, repo, number)
	if err != nil {
		return effects.ExternalState{}, err
	}
	present := make(map[string]bool, len(issue.Labels))
	for _, l := range issue.Labels {
		present[strings.ToLower(l.GetName())] = true
	}
	applied := true
	for _, l := range add {
		if !present[strings.ToLower(l)] {
			applied = false
		}
	}
	if remove != "" && present[strings.ToLower(remove)] {
		applied = false
	}
	state := effects.ExternalState{Applied: applied}
	if applied {
		state.Provenance = owner + "/" + repo + "#" + strconv.Itoa(number)
	}
	return state, nil
}
