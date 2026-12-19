package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

type prowQueueRecorder struct {
	statuses []map[string]string
	comments int
	bodies   []string
	// labels records the label names each AddLabels call carried, in order.
	labels []string
	// commentDelay stalls the comment list/create handlers, standing in for
	// a slow API while the caller's deadline runs out.
	commentDelay time.Duration
}

func (rec *prowQueueRecorder) stall(r *http.Request) {
	if rec.commentDelay <= 0 {
		return
	}
	select {
	case <-time.After(rec.commentDelay):
	case <-r.Context().Done():
	}
}

func prowQueueServer(t *testing.T, label string, statusCode int, rec *prowQueueRecorder) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7":
			json.NewEncoder(w).Encode(map[string]any{"head": map[string]string{"sha": "0123456789abcdef"}})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/labels/"):
			json.NewEncoder(w).Encode(map[string]any{"name": strings.TrimPrefix(r.URL.Path, "/repos/acme/widget/labels/")})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widget/pulls/7/reviews":
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]any{"id": 1, "state": "APPROVED"})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widget/issues/7/labels":
			// go-github sends the label names as a bare JSON array.
			var names []string
			if err := json.NewDecoder(r.Body).Decode(&names); err != nil {
				t.Fatalf("decode label request: %v", err)
			}
			rec.labels = append(rec.labels, names...)
			json.NewEncoder(w).Encode([]map[string]any{{"name": label}})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widget/statuses/0123456789abcdef":
			var req map[string]string
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatalf("decode status request: %v", err)
			}
			rec.statuses = append(rec.statuses, req)
			if statusCode != http.StatusCreated {
				w.WriteHeader(statusCode)
				json.NewEncoder(w).Encode(map[string]any{"message": "Resource not accessible by integration"})
				return
			}
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]any{"id": 1})
		case r.Method == http.MethodGet && r.URL.Path == "/user":
			json.NewEncoder(w).Encode(map[string]any{"login": "hive-bot", "id": 1})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/issues/7/comments":
			rec.stall(r)
			items := []map[string]any{}
			for i, b := range rec.bodies {
				items = append(items, map[string]any{"id": i + 1, "body": b, "user": map[string]any{"login": "hive-bot", "id": 1}})
			}
			json.NewEncoder(w).Encode(items)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widget/issues/7/comments":
			rec.stall(r)
			rec.comments++
			var req map[string]string
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatalf("decode comment request: %v", err)
			}
			rec.bodies = append(rec.bodies, req["body"])
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]any{"id": 2})
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
}

func TestQueuePRAutoMergeBindsProwLgtm(t *testing.T) {
	for _, label := range []string{"lgtm", "LGTM"} {
		t.Run(label, func(t *testing.T) {
			rec := &prowQueueRecorder{}
			api := prowQueueServer(t, label, http.StatusCreated, rec)
			defer api.Close()
			c := NewClient("token", "acme", []string{"widget"}, nil, api.URL)
			c.SetAutoMergeLabel(label)
			if err := c.QueuePRAutoMerge(context.Background(), "acme/widget", 7, "alice"); err != nil {
				t.Fatalf("QueuePRAutoMerge returned error: %v", err)
			}
			if len(rec.statuses) != 1 {
				t.Fatalf("status calls = %d, want 1", len(rec.statuses))
			}
			got := rec.statuses[0]
			if got["context"] != "prow/lgtm" || got["state"] != "success" || got["description"] != "lgtm by alice at 0123456" {
				t.Fatalf("status = %v", got)
			}
			if rec.comments != 0 {
				t.Fatalf("comments = %d, want 0", rec.comments)
			}
			// Tide needs both labels: applying only lgtm left the PR at
			// stage/080 unable to merge (hivecommons/hive#25338).
			if !slices.Contains(rec.labels, label) || !slices.Contains(rec.labels, prowApprovedLabel) {
				t.Fatalf("labels applied = %v, want %s and approved", rec.labels, label)
			}
		})
	}
}

// TestQueuePRAutoMergeNonProwLabelSkipsApproved: only the Prow `lgtm` label
// implies Tide. A repo that configures another merge label keeps exactly one
// label, so the hive never writes Prow's `approved` marker elsewhere.
func TestQueuePRAutoMergeNonProwLabelSkipsApproved(t *testing.T) {
	rec := &prowQueueRecorder{}
	api := prowQueueServer(t, "hive/auto-merge", http.StatusCreated, rec)
	defer api.Close()
	c := NewClient("token", "acme", []string{"widget"}, nil, api.URL)
	c.SetAutoMergeLabel("hive/auto-merge")
	if err := c.QueuePRAutoMerge(context.Background(), "acme/widget", 7, "alice"); err != nil {
		t.Fatalf("QueuePRAutoMerge returned error: %v", err)
	}
	if slices.Contains(rec.labels, prowApprovedLabel) {
		t.Fatalf("labels applied = %v, want no approved on a non-Prow label", rec.labels)
	}
}

func TestQueuePRAutoMergeOtherLabelSetsNoStatus(t *testing.T) {
	rec := &prowQueueRecorder{}
	api := prowQueueServer(t, "hive/auto-merge", http.StatusCreated, rec)
	defer api.Close()
	c := NewClient("token", "acme", []string{"widget"}, nil, api.URL)
	c.SetAutoMergeLabel("hive/auto-merge")
	if err := c.QueuePRAutoMerge(context.Background(), "acme/widget", 7, "alice"); err != nil {
		t.Fatalf("QueuePRAutoMerge returned error: %v", err)
	}
	if len(rec.statuses) != 0 {
		t.Fatalf("status calls = %d, want 0", len(rec.statuses))
	}
}

func TestQueuePRAutoMergeStatusFailureCommentsAndSucceeds(t *testing.T) {
	rec := &prowQueueRecorder{}
	api := prowQueueServer(t, "lgtm", http.StatusForbidden, rec)
	defer api.Close()
	c := NewClient("token", "acme", []string{"widget"}, nil, api.URL)
	c.SetAutoMergeLabel("lgtm")
	if err := c.QueuePRAutoMerge(context.Background(), "acme/widget", 7, "alice"); err != nil {
		t.Fatalf("QueuePRAutoMerge returned error: %v", err)
	}
	if len(rec.statuses) != 1 || rec.comments != 1 {
		t.Fatalf("status calls = %d, comments = %d, want 1 and 1", len(rec.statuses), rec.comments)
	}
}

func TestBindProwLgtmWarningUsesLiveContextAndPostsOnce(t *testing.T) {
	rec := &prowQueueRecorder{}
	api := prowQueueServer(t, "lgtm", http.StatusForbidden, rec)
	defer api.Close()
	c := NewClient("token", "acme", []string{"widget"}, nil, api.URL)
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	for i := 0; i < 2; i++ {
		if err := c.bindProwLgtm(expired, "acme", "widget", 7, "0123456789abcdef", "alice"); err == nil {
			t.Fatalf("pass %d: want the status error returned", i)
		}
	}
	if rec.comments != 1 {
		t.Fatalf("warning comments = %d, want 1", rec.comments)
	}
}

func TestBindProwLgtmWarningSkipsWithdrawnCaller(t *testing.T) {
	rec := &prowQueueRecorder{}
	api := prowQueueServer(t, "lgtm", http.StatusForbidden, rec)
	defer api.Close()
	c := NewClient("token", "acme", []string{"widget"}, nil, api.URL)
	withdrawn, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.bindProwLgtm(withdrawn, "acme", "widget", 7, "0123456789abcdef", "alice"); err == nil {
		t.Fatal("want the status error returned")
	}
	if rec.comments != 0 {
		t.Fatalf("warning comments = %d, want 0 after the caller cancelled", rec.comments)
	}
}

func TestBindProwLgtmWarningOutlivesCallerDeadline(t *testing.T) {
	rec := &prowQueueRecorder{commentDelay: 300 * time.Millisecond}
	api := prowQueueServer(t, "lgtm", http.StatusForbidden, rec)
	defer api.Close()
	c := NewClient("token", "acme", []string{"widget"}, nil, api.URL)
	// Live when the status call fails, but expiring while the warning is
	// still being looked up and posted.
	sliver, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	err := c.bindProwLgtm(sliver, "acme", "widget", 7, "0123456789abcdef", "alice")
	if err == nil {
		t.Fatal("want the status error returned")
	}
	if errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "warning comment:") {
		t.Fatalf("warning followed the caller's deadline: %v", err)
	}
	if rec.comments != 1 {
		t.Fatalf("warning comments = %d, want 1 despite the caller's deadline expiring", rec.comments)
	}
}

// The permission wording is the github_app_statuses_permission_missing
// self-report keyword, so it must name only the 403; any other failure logs
// the neutral line and stays out of the operator-only permission class.
func TestBindProwLgtmWarningNamesPermissionOnlyOn403(t *testing.T) {
	for _, tc := range []struct {
		status     int
		wantPerm   bool
		wantPrefix string
	}{
		{status: http.StatusForbidden, wantPerm: true},
		{status: http.StatusBadGateway, wantPerm: false},
		{status: http.StatusUnprocessableEntity, wantPerm: false},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			rec := &prowQueueRecorder{}
			api := prowQueueServer(t, "lgtm", tc.status, rec)
			defer api.Close()
			var logBuf bytes.Buffer
			c := NewClient("token", "acme", []string{"widget"}, slog.New(slog.NewTextHandler(&logBuf, nil)), api.URL)
			if err := c.bindProwLgtm(context.Background(), "acme", "widget", 7, "0123456789abcdef", "alice"); err == nil {
				t.Fatal("want the status error returned")
			}
			logs := logBuf.String()
			if !strings.Contains(logs, "could not set the prow/lgtm commit status") {
				t.Fatalf("status failure not logged: %q", logs)
			}
			if got := strings.Contains(logs, prowLgtmStatusForbiddenMsg); got != tc.wantPerm {
				t.Fatalf("permission wording present = %v, want %v: %q", got, tc.wantPerm, logs)
			}
			if rec.comments != 1 {
				t.Fatalf("warning comments = %d, want 1", rec.comments)
			}
		})
	}
}

// Without Commit statuses write the App is in a configuration state, not a
// fault (#22303): the first 403 is logged once, later bindings on the repo
// skip the write GitHub would refuse and still return the reporting error,
// and the once-per-PR comment stands in for the binding.
func TestBindProwLgtmDegradesAfterStatuses403(t *testing.T) {
	rec := &prowQueueRecorder{}
	api := prowQueueServer(t, "lgtm", http.StatusForbidden, rec)
	defer api.Close()
	var logBuf bytes.Buffer
	c := NewClient("token", "acme", []string{"widget"}, slog.New(slog.NewTextHandler(&logBuf, nil)), api.URL)
	for i := range 3 {
		err := c.bindProwLgtm(context.Background(), "acme", "widget", 7, "0123456789abcdef", "alice")
		if err == nil {
			t.Fatalf("pass %d: want the reporting error returned", i)
		}
		if i > 0 && !errors.Is(err, ErrStatusesWriteSkipped) {
			t.Fatalf("pass %d: err = %v, want ErrStatusesWriteSkipped", i, err)
		}
	}
	if len(rec.statuses) != 1 {
		t.Fatalf("status writes = %d, want 1 (later passes skip the refused write)", len(rec.statuses))
	}
	if got := strings.Count(logBuf.String(), prowLgtmStatusForbiddenMsg); got != 1 {
		t.Fatalf("permission WARN logged %d times, want once per run:\n%s", got, logBuf.String())
	}
	if rec.comments != 1 {
		t.Fatalf("warning comments = %d, want 1", rec.comments)
	}
}

// A non-403 failure is not a missing grant: the next binding writes again.
func TestBindProwLgtmRetriesAfterNon403(t *testing.T) {
	rec := &prowQueueRecorder{}
	api := prowQueueServer(t, "lgtm", http.StatusBadGateway, rec)
	defer api.Close()
	c := NewClient("token", "acme", []string{"widget"}, nil, api.URL)
	for i := range 2 {
		if err := c.bindProwLgtm(context.Background(), "acme", "widget", 7, "0123456789abcdef", "alice"); err == nil || errors.Is(err, ErrStatusesWriteSkipped) {
			t.Fatalf("pass %d: err = %v, want the 502 returned", i, err)
		}
	}
	if len(rec.statuses) != 2 {
		t.Fatalf("status writes = %d, want 2", len(rec.statuses))
	}
}

// The boot grant check marks the whole installation; the cooldown lets one
// write probe again, and a write that succeeds lifts every mark.
func TestStatusesGrantMemo(t *testing.T) {
	var m statusesGrantMemo
	now := time.Date(2026, 12, 8, 14, 0, 0, 0, time.UTC)
	if m.denied("acme/widget", now) {
		t.Fatal("zero memo denies")
	}
	if !m.markDenied(statusesInstallationKey, now) {
		t.Fatal("first mark is not the run's first")
	}
	if !m.denied("Acme/Widget", now) || !m.denied("other/repo", now.Add(statusesDeniedCooldown-time.Second)) {
		t.Fatal("installation mark does not cover every repository within the cooldown")
	}
	if m.denied("acme/widget", now.Add(statusesDeniedCooldown)) {
		t.Fatal("mark outlived the cooldown")
	}
	if m.markDenied("acme/widget", now) {
		t.Fatal("second mark reported as the run's first")
	}
	m.allowed("ACME/widget")
	if m.denied("acme/widget", now) || m.denied("other/repo", now) {
		t.Fatal("a successful write did not lift the marks")
	}
}
