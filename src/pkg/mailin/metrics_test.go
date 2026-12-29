package mailin

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/mailin/wire"
)

func scrape(m *Metrics) string {
	w := httptest.NewRecorder()
	m.ServeHTTP(w, httptest.NewRequest(http.MethodGet, metricsPath, nil))
	return w.Body.String()
}

func wantSeries(t *testing.T, exposition string, series ...string) {
	t.Helper()
	for _, s := range series {
		if !strings.Contains(exposition, "\n"+s+"\n") {
			t.Errorf("no series %q in:\n%s", s, exposition)
		}
	}
}

func TestMetricsCountSMTPOutcomes(t *testing.T) {
	m := NewMetrics()
	hub := &fakeHub{}
	addr := startServer(t, Options{Hub: hub, Metrics: m})
	c := dial(t, addr)

	if err := c.Mail("bounce@example.com", nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Rcpt("hive@unknown.hive.hivecommons.dev", nil); smtpCode(err) != 550 {
		t.Fatalf("unknown host: %v", err)
	}
	if err := c.Reset(); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		hubErr error
		code   int
	}{{nil, 0}, {errors.New("hub down"), 451}, {ErrRejected, 550}} {
		hub.mu.Lock()
		hub.err = func(wire.Delivery) error { return step.hubErr }
		hub.mu.Unlock()
		err := send(t, c, "bounce@example.com", []string{"hive@" + testHost}, inviteMail(t, "zoom.ics"))
		if smtpCode(err) != step.code {
			t.Fatalf("hub error %v: reply %v, want %d", step.hubErr, err, step.code)
		}
	}

	got := scrape(m)
	wantSeries(t, got,
		`hive_mx_command_refusals_total{stage="rcpt_to",outcome="rejected",reason="unknown_recipient"} 1`,
		`hive_mx_messages_total{outcome="accepted",reason="none",kind="invite"} 1`,
		`hive_mx_messages_total{outcome="deferred",reason="delivery_failed",kind="invite"} 1`,
		`hive_mx_messages_total{outcome="rejected",reason="hive_refused",kind="invite"} 1`,
		`hive_mx_auth_total{check="spf",result="pass"} 3`,
		`hive_mx_auth_total{check="dkim",result="none"} 3`,
		`hive_mx_auth_total{check="dmarc",result="pass"} 3`,
		`hive_mx_hub_delivery_total{result="ok"} 1`,
		`hive_mx_hub_delivery_total{result="failed"} 1`,
		`hive_mx_hub_delivery_total{result="rejected"} 1`,
	)
	// Senders, hosts and addresses stay in the log.
	for _, private := range []string{"example.com", "hivecommons.dev", "127.0.0.1"} {
		if strings.Contains(got, private) {
			t.Errorf("exposition names %q:\n%s", private, got)
		}
	}
}

func TestMetricsHostListStaleness(t *testing.T) {
	m := NewMetrics()
	s := &HostSet{Metrics: m}
	wantSeries(t, scrape(m),
		`hive_mx_host_list_last_success_timestamp_seconds 0`,
		`hive_mx_host_list_refreshes_total{result="failed"} 0`,
	)

	// A cancelled context makes Refresh load once and return.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := &flakyFetcher{hosts: []string{"a.example", "b.example"}}
	start := time.Now().Unix()
	s.Refresh(ctx, f, time.Hour, slog.New(slog.DiscardHandler))
	last := m.refreshed
	if last.Unix() < start {
		t.Fatalf("last success %v was not set", last)
	}
	s.Refresh(ctx, f, time.Hour, slog.New(slog.DiscardHandler))
	if !m.refreshed.Equal(last) {
		t.Fatal("a failed refresh moved the last success time")
	}
	wantSeries(t, scrape(m),
		`hive_mx_host_list_refreshes_total{result="ok"} 1`,
		`hive_mx_host_list_refreshes_total{result="failed"} 1`,
		`hive_mx_host_list_hosts 2`,
	)
}

func TestDKIMResult(t *testing.T) {
	for want, results := range map[string][]wire.DKIMResult{
		resultNone:      nil,
		resultPass:      {{Result: resultFail}, {Result: resultPass}},
		resultTempError: {{Result: resultFail}, {Result: resultTempError}},
		resultPermError: {{Result: resultPermError}},
	} {
		if got := dkimResult(results); got != want {
			t.Errorf("dkimResult(%v) = %q, want %q", results, got, want)
		}
	}
}
