package dashboard

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/github"
)

// fixDeferredReadErr is the error a refused fix-queue PR read carries: the
// transport fails the request in place of a response, wrapped in the
// url.Error go-github returns, the way the critical reserve refuses it below
// github.api_critical (ErrAPIBudgetReserve matches ErrPacingShed).
func fixDeferredReadErr() error {
	return &url.Error{Op: "Get", URL: "https://api.github.com/repos/hivecommons/hive/pulls/26238", Err: github.ErrPacingShed}
}

// hivecommons/hive#26465: below the GitHub API critical reserve the transport
// refuses every fix-queue PR read until the reset, and the dispatch and
// requeue loops keep asking — 1968 WARNs in ten minutes on the reporting
// hive, which self-reported as unclassified_error_repeated. A deferral is a
// stand-down, not a failure: it logs at Debug, the way the verify-close sweep
// (hivecommons/hive#26290) and the open-PR guard (hivecommons/hive#26393)
// already treat theirs. A read that fails on the merits stays at Warn.
func TestFixQueuePRMetaReadDeferralLogsDebugNotWarn(t *testing.T) {
	hub, _ := covK2Hub(t)
	var logs bytes.Buffer
	hub.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	hub.fixPRReadHook = func(context.Context, string, int) (*gh.PullRequest, error) {
		return nil, fixDeferredReadErr()
	}
	title, prURL, head := hub.fixPRMeta(context.Background(), "hivecommons/hive", 26238)
	if title != "" || prURL != "" || head != "" {
		t.Fatalf("fixPRMeta = %q, %q, %q; want empty on a refused read", title, prURL, head)
	}
	out := logs.String()
	if !strings.Contains(out, "level=DEBUG") || !strings.Contains(out, "deferred by api pacing") {
		t.Fatalf("deferred read logged %q; want a Debug stand-down line", out)
	}
	if strings.Contains(out, "level=WARN") {
		t.Fatalf("deferred read logged a WARN:\n%s", out)
	}

	// A read that fails on the merits keeps its Warn.
	logs.Reset()
	hub.fixPRReadHook = func(context.Context, string, int) (*gh.PullRequest, error) {
		return nil, errors.New("409 Conflict")
	}
	hub.fixPRMeta(context.Background(), "hivecommons/hive", 26238)
	out = logs.String()
	if !strings.Contains(out, "level=WARN") || strings.Contains(out, "level=DEBUG") {
		t.Fatalf("real read failure logged %q; want the Warn to stand", out)
	}
}

// The dispatch check's state read (dropClosedFixes) is the same stand-down:
// a refused read holds the dispatch for the next pass at Debug, not Warn —
// the second sighting of the same episode reported 283 of those in ten
// minutes (hivecommons/hive#26465).
func TestFixQueueStateReadDeferralHoldsAtDebug(t *testing.T) {
	hub, _ := covK2Hub(t)
	var logs bytes.Buffer
	hub.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	hub.fixPRStateHook = func(context.Context, string, int) (fixPRState, string, error) {
		return fixPRStateUnchecked, "", fixDeferredReadErr()
	}
	items := []fixqueue.Item{{Repo: "hivecommons/hive", Number: 26238, HeadSHA: "6be425a93fe8",
		Cause: fixqueue.Cause{Check: "build", Signature: "check-failing:build"}}}
	dropped, hold := hub.dropClosedFixes("", items)
	if dropped || !hold {
		t.Fatalf("dropClosedFixes = dropped=%v hold=%v; want the dispatch held, nothing dropped", dropped, hold)
	}
	out := logs.String()
	if !strings.Contains(out, "level=DEBUG") || !strings.Contains(out, "deferred by api pacing") {
		t.Fatalf("deferred state read logged %q; want a Debug stand-down line", out)
	}
	if strings.Contains(out, "level=WARN") {
		t.Fatalf("deferred state read logged a WARN:\n%s", out)
	}
}
