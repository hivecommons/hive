package mailin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/hivecommons/hive/pkg/mailin/wire"
)

// hive-mx's metrics (hivecommons/hive#28235). Each counter is recorded on
// the OTel global meter, a no-op until an SDK provider is registered, and
// kept here for the text exposition on the health listener, so a scraper
// needs no collector.
//
// Label values are fixed enums only. Never a sender domain, remote IP,
// recipient host, delivery id or path: those stay in the log.

const (
	instrumentationName = "github.com/hivecommons/hive/pkg/mailin"
	metricsPath         = "/metrics"

	// labelNone is the value of a label that does not apply: the reason of
	// an accepted message, the kind of one that never parsed.
	labelNone = "none"

	// The result label of a hub delivery or a host list refresh.
	countOK       = "ok"
	countRejected = "rejected"
	countFailed   = "failed"
)

// counterDesc is one counter: its OTel name and its label names.
type counterDesc struct {
	name, help string
	labels     []string
}

// promName is the counter's name in the text exposition.
func (c counterDesc) promName() string { return strings.ReplaceAll(c.name, ".", "_") + "_total" }

var (
	messagesCounter = counterDesc{"hive_mx.messages",
		"Messages received with DATA, by outcome, reason and kind.", []string{"outcome", "reason", "kind"}}
	refusalsCounter = counterDesc{"hive_mx.command_refusals",
		"Commands refused at MAIL FROM or RCPT TO, by stage, outcome and reason.", []string{"stage", "outcome", "reason"}}
	authCounter = counterDesc{"hive_mx.auth",
		"SPF, DKIM and DMARC results, one of each per authenticated message.", []string{"check", "result"}}
	hubDeliveryCounter = counterDesc{"hive_mx.hub_delivery",
		"Deliveries posted to the hub, one per recipient, by result.", []string{"result"}}
	hostRefreshCounter = counterDesc{"hive_mx.host_list_refreshes",
		"Host list refreshes from the hub, by result.", []string{"result"}}

	counterDescs = []counterDesc{messagesCounter, refusalsCounter, authCounter, hubDeliveryCounter, hostRefreshCounter}
)

// Metrics counts what the receiver does and serves the counts as Prometheus
// text. A nil *Metrics records nothing.
type Metrics struct {
	instruments map[string]metric.Int64Counter

	mu sync.Mutex
	// counts is counter name, then rendered label set, then value.
	counts    map[string]map[string]uint64
	hosts     int
	refreshed time.Time
}

// NewMetrics builds the instruments.
func NewMetrics() *Metrics {
	meter := otel.Meter(instrumentationName)
	m := &Metrics{
		instruments: make(map[string]metric.Int64Counter, len(counterDescs)),
		counts:      make(map[string]map[string]uint64, len(counterDescs)),
	}
	for _, c := range counterDescs {
		// The constructor only fails on an invalid name; these are constants,
		// and the returned instrument is a usable no-op either way.
		m.instruments[c.name], _ = meter.Int64Counter(c.name, metric.WithDescription(c.help))
		m.counts[c.name] = map[string]uint64{}
	}
	// These series start at 0, so the first failure is an increase an alert
	// can see.
	for _, r := range []string{countOK, countRejected, countFailed} {
		m.counts[hubDeliveryCounter.name][labelSet(hubDeliveryCounter, r)] = 0
	}
	for _, r := range []string{countOK, countFailed} {
		m.counts[hostRefreshCounter.name][labelSet(hostRefreshCounter, r)] = 0
	}
	return m
}

// labelSet renders c's labels with values, which are fixed enums and so
// need no escaping.
func labelSet(c counterDesc, values ...string) string {
	pairs := make([]string, len(values))
	for i, v := range values {
		pairs[i] = c.labels[i] + `="` + v + `"`
	}
	return strings.Join(pairs, ",")
}

func (m *Metrics) add(c counterDesc, values ...string) {
	if m == nil {
		return
	}
	attrs := make([]attribute.KeyValue, len(values))
	for i, v := range values {
		if v == "" {
			values[i] = labelNone
		}
		attrs[i] = attribute.String(c.labels[i], values[i])
	}
	m.mu.Lock()
	m.counts[c.name][labelSet(c, values...)]++
	m.mu.Unlock()
	m.instruments[c.name].Add(context.Background(), 1, metric.WithAttributes(attrs...))
}

func (m *Metrics) message(outcome, reason string, kind wire.Kind) {
	m.add(messagesCounter, outcome, reason, string(kind))
}

func (m *Metrics) refusal(stage, outcome, reason string) {
	m.add(refusalsCounter, stage, outcome, reason)
}

func (m *Metrics) auth(a wire.Auth) {
	m.add(authCounter, "spf", a.SPF)
	m.add(authCounter, "dkim", dkimResult(a.DKIM))
	m.add(authCounter, "dmarc", a.DMARC)
}

// dkimResult is a message's one DKIM result over all its signatures: pass
// when any passed (DMARC needs only one), "none" when it has none.
func dkimResult(results []wire.DKIMResult) string {
	for _, want := range []string{resultPass, resultTempError, resultFail, resultPermError} {
		if slices.ContainsFunc(results, func(r wire.DKIMResult) bool { return r.Result == want }) {
			return want
		}
	}
	return resultNone
}

// hubDelivery counts one Deliver call by the error it returned.
func (m *Metrics) hubDelivery(err error) {
	result := countOK
	switch {
	case errors.Is(err, ErrRejected):
		result = countRejected
	case err != nil:
		result = countFailed
	}
	m.add(hubDeliveryCounter, result)
}

// hostRefresh counts one host list refresh; a successful one, which loaded
// hosts hosts, also moves the staleness gauge.
func (m *Metrics) hostRefresh(err error, hosts int) {
	if m == nil {
		return
	}
	if err != nil {
		m.add(hostRefreshCounter, countFailed)
		return
	}
	m.mu.Lock()
	m.hosts, m.refreshed = hosts, time.Now()
	m.mu.Unlock()
	m.add(hostRefreshCounter, countOK)
}

// ServeHTTP writes the text exposition, format 0.0.4, without a Prometheus
// client library.
func (m *Metrics) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	var b strings.Builder
	m.write(&b)
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = io.WriteString(w, b.String())
}

func (m *Metrics) write(b *strings.Builder) {
	m.mu.Lock()
	defer m.mu.Unlock()
	header := func(name, help, typ string) {
		fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
	}
	for _, c := range counterDescs {
		name := c.promName()
		header(name, c.help, "counter")
		for _, labels := range slices.Sorted(maps.Keys(m.counts[c.name])) {
			fmt.Fprintf(b, "%s{%s} %d\n", name, labels, m.counts[c.name][labels])
		}
	}
	var last int64
	if !m.refreshed.IsZero() {
		last = m.refreshed.Unix()
	}
	const lastName, hostsName = "hive_mx_host_list_last_success_timestamp_seconds", "hive_mx_host_list_hosts"
	header(lastName, "Unix time of the last successful host list refresh, 0 before the first.", "gauge")
	fmt.Fprintf(b, "%s %d\n", lastName, last)
	header(hostsName, "Hive hosts in the list hive-mx accepts mail for.", "gauge")
	fmt.Fprintf(b, "%s %d\n", hostsName, m.hosts)
}
