package taskworkflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// received is one request a test receiver saw.
type received struct {
	header http.Header
	body   []byte
	path   string
}

func newReceiver(t *testing.T, status func(n int) int) (*httptest.Server, chan received) {
	t.Helper()
	ch := make(chan received, 32)
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		n++
		code := status(n)
		mu.Unlock()
		ch <- received{header: r.Header.Clone(), body: b, path: r.URL.RequestURI()}
		w.WriteHeader(code)
	}))
	t.Cleanup(srv.Close)
	return srv, ch
}

func always(code int) func(int) int { return func(int) int { return code } }

// loopbackConfig lets a test reach its httptest server on 127.0.0.1.
func loopbackConfig() NotifyConfig {
	return NotifyConfig{Enabled: true, AllowedPrivateHosts: []string{"127.0.0.1"}}
}

func fastNotifier(t *testing.T, secrets *NotifySecretStore, cfg NotifyConfig, logs *bytes.Buffer, records *[]NotifyRecord) *Notifier {
	t.Helper()
	var mu sync.Mutex
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if logs != nil {
		logger = slog.New(slog.NewTextHandler(logs, nil))
	}
	return NewNotifier(NotifierOptions{
		Secrets: secrets,
		Config:  func() NotifyConfig { return cfg },
		Record: func(_, _ string, rec NotifyRecord) {
			if records != nil {
				mu.Lock()
				*records = append(*records, rec)
				mu.Unlock()
			}
		},
		Logger:     logger,
		Proxy:      func(string) *url.URL { return nil },
		Attempts:   3,
		Backoff:    time.Millisecond,
		MaxBackoff: 2 * time.Millisecond,
		Timeout:    2 * time.Second,
	})
}

func testJob(url string) notifyJob {
	r := Run{ID: "r-1", Workflow: "regression", Status: RunSucceeded, Trigger: Trigger{Kind: TriggerManual, By: "owner"},
		Params: map[string]string{"build": "PARAM-MARKER"}}
	return notifyJob{url: url, workflow: "regression", payload: BuildNotifyPayload(r, nil, "d-test", time.Now())}
}

const notifyDoc = `apiVersion: workflow.hivecommons.dev/v1alpha1
kind: TaskWorkflow
metadata: {name: notified}
spec:
  params: [{name: build, required: true}]
  notify: {url: "%URL%/hooks/PATH-TOKEN?k=QUERY-TOKEN", events: [run, step]}
  steps:
    - {id: deploy, agent: bob-1, prompt: "PROMPT-MARKER deploy {{params.build}}"}
`

func TestNotifyEndToEndSignedStateOnly(t *testing.T) {
	srv, got := newReceiver(t, always(http.StatusNoContent))
	h := newHarness(t, strings.Replace(notifyDoc, "%URL%", srv.URL, 1), "bob-1")
	secrets := NewNotifySecretStore(t.TempDir(), nil)
	secret, _, err := secrets.Create("notified", "owner")
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	n := fastNotifier(t, secrets, loopbackConfig(), &logs, nil)
	n.o.Record = h.eng.RecordNotification
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n.Start(ctx)
	h.eng.OnRunFinished, h.eng.OnStepFinished = n.RunFinished, n.StepFinished

	r := h.start("notified", map[string]string{"build": "PARAM-MARKER"})
	h.tickN(2)
	if err := h.report(r, "deploy", true, "RESULT-MARKER"); err != nil {
		t.Fatal(err)
	}
	h.tickN(2)

	events := map[string]received{}
	deadline := time.After(10 * time.Second)
	for len(events) < 2 {
		select {
		case rc := <-got:
			events[rc.header.Get(NotifyHeaderEvent)] = rc
		case <-deadline:
			t.Fatalf("got %d notifications, want a step and a run event", len(events))
		}
	}
	for event, rc := range events {
		if !VerifyNotifySignature(secret, rc.body, rc.header.Get(NotifyHeaderSignature)) {
			t.Errorf("%s: signature does not verify", event)
		}
		if VerifyNotifySignature(secret, append(rc.body, ' '), rc.header.Get(NotifyHeaderSignature)) {
			t.Errorf("%s: a changed body must not verify", event)
		}
		if rc.header.Get(NotifyHeaderDelivery) == "" || rc.header.Get("Content-Type") != notifyContentType {
			t.Errorf("%s: headers = %v", event, rc.header)
		}
		for _, banned := range []string{"PARAM-MARKER", "PROMPT-MARKER", "RESULT-MARKER", secret, "owner"} {
			if bytes.Contains(rc.body, []byte(banned)) {
				t.Errorf("%s body carries %q: %s", event, banned, rc.body)
			}
		}
		var p NotifyPayload
		if err := json.Unmarshal(rc.body, &p); err != nil {
			t.Fatal(err)
		}
		if p.Workflow != "notified" || p.RunID != r.ID || p.SchemaVersion != NotifySchemaVersion || p.DeliveryID != rc.header.Get(NotifyHeaderDelivery) {
			t.Errorf("%s payload = %+v", event, p)
		}
	}
	if p := events[NotifyEventStepFinished]; !bytes.Contains(p.body, []byte(`"status":"succeeded"`)) {
		t.Errorf("step event = %s", p.body)
	}
	if p := events[NotifyEventRunFinished]; !bytes.Contains(p.body, []byte(`"run_status":"succeeded"`)) || !bytes.Contains(p.body, []byte(`"steps":[`)) {
		t.Errorf("run event = %s", p.body)
	}

	// Outcomes land on the run.
	waitFor(t, func() bool {
		run := h.run("notified", r.ID)
		ok := 0
		for _, rec := range run.Notifications {
			if rec.Outcome == NotifyDelivered && rec.Attempts == 1 {
				ok++
			}
		}
		return ok == 2
	})
	for _, banned := range []string{secret, "PATH-TOKEN", "QUERY-TOKEN", "sha256="} {
		if strings.Contains(logs.String(), banned) {
			t.Errorf("log carries %q:\n%s", banned, logs.String())
		}
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}

func TestNotifyTargetRules(t *testing.T) {
	resolve := func(_ context.Context, host string) ([]string, error) {
		switch host {
		case "public.example":
			return []string{"93.184.216.34"}, nil
		case "rebind.example":
			return []string{"10.1.2.3"}, nil
		case "mixed.example":
			return []string{"93.184.216.34", "192.168.1.1"}, nil
		case "meta.example":
			return []string{"169.254.169.254"}, nil
		case "localhost":
			return []string{"127.0.0.1"}, nil
		}
		return nil, errors.New("no such host")
	}
	n := NewNotifier(NotifierOptions{Resolve: resolve})
	cases := []struct {
		url     string
		allowed []string
		ok      bool
	}{
		{"https://public.example/hooks", nil, true},
		{"http://public.example/hooks", nil, false},
		{"ftp://public.example/hooks", nil, false},
		{"https://user:pw@public.example/hooks", nil, false},
		{"https://rebind.example/hooks", nil, false},
		{"https://rebind.example/hooks", []string{"rebind.example"}, true},
		{"https://mixed.example/hooks", nil, false},
		{"https://nowhere.example/hooks", nil, false},
		{"https://meta.example/latest", []string{"meta.example"}, false},
		{"https://10.0.0.5/hooks", nil, false},
		{"https://10.0.0.5/hooks", []string{"10.0.0.5"}, true},
		{"https://169.254.169.254/latest/meta-data", []string{"169.254.169.254"}, false},
		{"https://[fd00:ec2::254]/latest", []string{"fd00:ec2::254"}, false},
		{"https://100.100.100.200/latest", []string{"100.100.100.200"}, false},
		{"https://metadata.google.internal/computeMetadata", []string{"metadata.google.internal"}, false},
		{"https://localhost/hooks", nil, false},
		{"https://localhost/hooks", []string{"localhost"}, true},
		{"http://127.0.0.1:9/hooks", nil, false},
		{"http://127.0.0.1:9/hooks", []string{"127.0.0.1"}, true},
		{"http://[::1]:9/hooks", []string{"::1"}, true},
		{"https://0x7f.1/hooks", nil, false},
		{"https://2130706433/hooks", nil, false},
		{"not a url", nil, false},
	}
	for _, c := range cases {
		_, _, err := n.checkTarget(context.Background(), c.url, NotifyConfig{Enabled: true, AllowedPrivateHosts: c.allowed})
		if (err == nil) != c.ok {
			t.Errorf("checkTarget(%q, allowed %v) err = %v, want ok=%v", c.url, c.allowed, err, c.ok)
		}
		if err != nil && !errors.Is(err, ErrNotifyTarget) {
			t.Errorf("%q: error %v is not ErrNotifyTarget", c.url, err)
		}
	}
}

func TestNotifyDialRecheck(t *testing.T) {
	// The pre-check passes a public answer; the dial sees a private one
	// (a rebinding name). The pinned dialer must refuse it.
	calls := 0
	resolve := func(_ context.Context, _ string) ([]string, error) {
		calls++
		if calls == 1 {
			return []string{"93.184.216.34"}, nil
		}
		return []string{"127.0.0.1"}, nil
	}
	var records []NotifyRecord
	n := fastNotifier(t, nil, NotifyConfig{Enabled: true}, nil, &records)
	n.o.Resolve = resolve
	n.o.Proxy = func(string) *url.URL { return nil }
	n.o.Attempts = 1
	_, reason := n.try(context.Background(), testJob("https://rebind.example/hooks"), []byte("{}"), "sha256=x")
	if !strings.Contains(reason, "private") {
		t.Fatalf("reason = %q, want the dial-time refusal", reason)
	}
}

func TestNotifyRetriesAndGivesUp(t *testing.T) {
	secrets := NewNotifySecretStore(t.TempDir(), nil)
	if _, _, err := secrets.Create("regression", "owner"); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		status   func(int) int
		outcome  string
		attempts int
	}{
		{"5xx then ok", func(n int) int {
			if n < 3 {
				return http.StatusBadGateway
			}
			return http.StatusOK
		}, NotifyDelivered, 3},
		{"429 retried", always(http.StatusTooManyRequests), NotifyFailed, 3},
		{"4xx not retried", always(http.StatusBadRequest), NotifyFailed, 1},
		{"redirect not followed", always(http.StatusFound), NotifyFailed, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, got := newReceiver(t, c.status)
			var records []NotifyRecord
			n := fastNotifier(t, secrets, loopbackConfig(), nil, &records)
			n.deliver(context.Background(), testJob(srv.URL+"/hooks"))
			if len(records) != 1 || records[0].Outcome != c.outcome || records[0].Attempts != c.attempts {
				t.Fatalf("records = %+v, want %s after %d", records, c.outcome, c.attempts)
			}
			if len(got) != c.attempts {
				t.Fatalf("receiver saw %d requests, want %d", len(got), c.attempts)
			}
		})
	}

	// A redirect's target is never contacted.
	target, hit := newReceiver(t, always(http.StatusOK))
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/stolen", http.StatusTemporaryRedirect)
	}))
	defer redir.Close()
	var records []NotifyRecord
	n := fastNotifier(t, secrets, loopbackConfig(), nil, &records)
	n.deliver(context.Background(), testJob(redir.URL+"/hooks"))
	if len(hit) != 0 || len(records) != 1 || records[0].Outcome != NotifyFailed {
		t.Fatalf("redirect: target hit %d times, records %+v", len(hit), records)
	}
}

func TestNotifyTimeout(t *testing.T) {
	secrets := NewNotifySecretStore(t.TempDir(), nil)
	if _, _, err := secrets.Create("regression", "owner"); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	}))
	defer slow.Close()
	defer close(release)
	var records []NotifyRecord
	n := fastNotifier(t, secrets, loopbackConfig(), nil, &records)
	n.o.Timeout = 50 * time.Millisecond
	n.o.Attempts = 2
	n.deliver(context.Background(), testJob(slow.URL+"/hooks"))
	if len(records) != 1 || records[0].Outcome != NotifyFailed || records[0].Attempts != 2 || records[0].Reason != "timed out" {
		t.Fatalf("records = %+v", records)
	}
}

func TestNotifySkipsAndFilters(t *testing.T) {
	secrets := NewNotifySecretStore(t.TempDir(), nil)
	var records []NotifyRecord
	run := Run{ID: "r-1", Workflow: "regression", Spec: TaskWorkflow{Spec: Spec{Notify: &Notify{URL: "https://public.example/h", Events: []string{NotifyEventRun}}}}}
	step := StepRun{ID: "deploy", Status: StepSucceeded}

	off := fastNotifier(t, secrets, NotifyConfig{Enabled: false}, nil, &records)
	off.RunFinished(run)
	if len(off.queue) != 0 {
		t.Fatal("nothing may be queued while the hive switch is off")
	}
	on := fastNotifier(t, secrets, NotifyConfig{Enabled: true}, nil, &records)
	on.StepFinished(run, step)
	if len(on.queue) != 0 {
		t.Fatal("a step event must not be queued when the workflow asked for run events only")
	}
	on.RunFinished(run)
	if len(on.queue) != 1 {
		t.Fatal("a run event must be queued")
	}
	noURL := run
	noURL.Spec.Spec.Notify = nil
	on.RunFinished(noURL)
	if len(on.queue) != 1 {
		t.Fatal("a workflow without notify must queue nothing")
	}

	// No secret: skipped, never sent unsigned.
	on.deliver(context.Background(), <-on.queue)
	if len(records) != 1 || records[0].Outcome != NotifySkipped {
		t.Fatalf("records = %+v", records)
	}
	// Turned off between queueing and sending: not sent.
	if _, _, err := secrets.Create("regression", "owner"); err != nil {
		t.Fatal(err)
	}
	records = nil
	srv, got := newReceiver(t, always(http.StatusOK))
	cfg := loopbackConfig()
	cfg.Enabled = false
	late := fastNotifier(t, secrets, cfg, nil, &records)
	late.deliver(context.Background(), testJob(srv.URL))
	if len(got) != 0 || len(records) != 1 || records[0].Outcome != NotifyFailed {
		t.Fatalf("switched off before sending: sent %d, records %+v", len(got), records)
	}
}

func TestNotifyQueueFullIsRecorded(t *testing.T) {
	var records []NotifyRecord
	n := fastNotifier(t, nil, NotifyConfig{Enabled: true}, nil, &records)
	run := Run{ID: "r-1", Workflow: "regression", Spec: TaskWorkflow{Spec: Spec{Notify: &Notify{URL: "https://public.example/h"}}}}
	for i := 0; i <= notifyQueueSize; i++ {
		n.RunFinished(run)
	}
	if len(records) != 1 || records[0].Outcome != NotifyDropped {
		t.Fatalf("records = %+v", records)
	}
}

func TestNotifySecretStore(t *testing.T) {
	s := NewNotifySecretStore(t.TempDir(), nil)
	first, info, err := s.Create("regression", "owner")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(first, NotifySecretPrefix) || len(first) < len(NotifySecretPrefix)+notifySecretBytes {
		t.Fatalf("secret = %q", first)
	}
	b, _ := json.Marshal(info)
	if strings.Contains(string(b), first) {
		t.Fatal("secret info must not carry the secret")
	}
	got, has, err := s.Info("regression")
	if err != nil || !has || got.CreatedBy != "owner" {
		t.Fatalf("Info = %+v %v %v", got, has, err)
	}
	second, _, err := s.Create("regression", "owner")
	if err != nil || second == first {
		t.Fatalf("re-create must give a new secret: %v", err)
	}
	if cur, _ := s.secret("regression"); cur != second {
		t.Fatal("re-create must replace the secret")
	}
	if err := s.Delete("regression"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.secret("regression"); !errors.Is(err, ErrNoNotifySecret) {
		t.Fatalf("deleted secret: %v", err)
	}
	if err := s.Delete("regression"); err != nil {
		t.Fatal("deleting twice is not an error")
	}
	if _, _, err := s.Create("../etc", "owner"); err == nil {
		t.Fatal("a bad workflow name must be refused")
	}
}

func TestNotifyPayloadIsStateOnly(t *testing.T) {
	now := time.Date(2026, 11, 30, 2, 0, 0, 0, time.UTC)
	r := Run{ID: "r-1", Workflow: "regression", Status: RunFailed, Reason: "cancelled by alice", Params: map[string]string{"build": "x"},
		Trigger: Trigger{Kind: TriggerToken, By: "alice", TokenID: "tok_1"},
		Steps: []StepRun{
			{ID: "deploy", Status: StepFailed, Reason: "delivery-failed: pane busy on bob-1", Result: "secret result",
				Attempts: []Attempt{{N: 2, Agent: "bob-1", Status: AttemptFailed, Reason: ReasonTimeout, Result: "x", FinishedAt: &now}}},
			{ID: "report", Status: StepSkipped, Reason: "dependency deploy failed"},
		}}
	r.Steps[1].Attempts = []Attempt{{N: 1, Status: AttemptFailed, Reason: "free text from somewhere"}}
	p := BuildNotifyPayload(r, nil, "d-1", now)
	b, _ := json.Marshal(p)
	for _, banned := range []string{"alice", "tok_1", "secret result", "bob-1", "pane busy", "free text", `"build"`} {
		if strings.Contains(string(b), banned) {
			t.Errorf("payload carries %q: %s", banned, b)
		}
	}
	if len(p.Steps) != 2 || p.Steps[0].Reason != ReasonTimeout || p.Steps[0].Attempt != 2 || p.Steps[1].Reason != "" {
		t.Fatalf("steps = %+v", p.Steps)
	}
	if p.Trigger != TriggerToken || p.Event != NotifyEventRunFinished {
		t.Fatalf("payload = %+v", p)
	}
	sp := BuildNotifyPayload(r, &r.Steps[0], "d-2", now)
	if sp.Event != NotifyEventStepFinished || sp.Step == nil || sp.Steps != nil {
		t.Fatalf("step payload = %+v", sp)
	}
}

func TestRecordNotificationBounded(t *testing.T) {
	h := newHarness(t, strings.Replace(notifyDoc, "%URL%", "https://public.example", 1), "bob-1")
	r := h.start("notified", map[string]string{"build": "1"})
	for i := 0; i < maxNotifyRecords+10; i++ {
		h.eng.RecordNotification("notified", r.ID, NotifyRecord{DeliveryID: "d", Attempts: i, Outcome: NotifyFailed})
	}
	got := h.run("notified", r.ID).Notifications
	if len(got) != maxNotifyRecords || got[len(got)-1].Attempts != maxNotifyRecords+9 {
		t.Fatalf("records = %d, last %+v", len(got), got[len(got)-1])
	}
	// Unknown run: ignored, no panic.
	h.eng.RecordNotification("notified", "r-20990101-0000-ffff", NotifyRecord{})
}

func TestValidateNotifyTarget(t *testing.T) {
	for url, want := range map[string]bool{
		"https://ci.example.com/hooks":     true,
		"http://localhost:8080/hooks":      true,
		"http://ci.example.com/hooks":      false,
		"https://metadata.google.internal": false,
	} {
		doc := "apiVersion: workflow.hivecommons.dev/v1alpha1\nkind: TaskWorkflow\nmetadata: {name: n}\nspec:\n  notify: {url: '" + url + "'}\n  steps: [{id: a, agent: scanner, prompt: x}]\n"
		w, err := Parse([]byte(doc))
		if err != nil {
			t.Fatal(err)
		}
		bad := false
		for _, d := range Validate(w, Env{}) {
			if d.Code == CodeBadNotify {
				bad = true
			}
		}
		if bad == want {
			t.Errorf("%s: task-bad-notify = %v, want ok=%v", url, bad, want)
		}
	}
}

func TestNotifyProxyNeverResolvesTheName(t *testing.T) {
	// A proxy must only ever be asked for a checked IP address, and a name
	// that resolves privately must be refused before the proxy is used.
	proxyHits := make(chan string, 4)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits <- r.Method + " " + r.Host
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	pu, _ := url.Parse(proxy.URL)
	resolve := func(_ context.Context, host string) ([]string, error) {
		if host == "rebind.example" {
			return []string{"10.0.0.9"}, nil
		}
		return []string{"93.184.216.34"}, nil
	}
	var records []NotifyRecord
	n := fastNotifier(t, nil, NotifyConfig{Enabled: true}, nil, &records)
	n.o.Resolve = resolve
	n.o.Proxy = func(string) *url.URL { return pu }
	n.o.Timeout = time.Second

	if _, reason := n.try(context.Background(), testJob("https://rebind.example/h"), []byte("{}"), "sha256=x"); reason == "" {
		t.Fatal("a private name must be refused")
	}
	if len(proxyHits) != 0 {
		t.Fatal("the proxy must not be contacted for a refused target")
	}
	_, _ = n.try(context.Background(), testJob("https://public.example/h"), []byte("{}"), "sha256=x")
	select {
	case hit := <-proxyHits:
		if hit != "CONNECT 93.184.216.34:443" {
			t.Fatalf("proxy was asked for %q, want the pinned address", hit)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the proxy was not used for a public target")
	}
}

func TestNotifyRefusedIsNotRetriedAndAllowlistForms(t *testing.T) {
	calls := 0
	resolve := func(_ context.Context, _ string) ([]string, error) {
		calls++
		if calls == 1 {
			return []string{"93.184.216.34"}, nil
		}
		return []string{"127.0.0.1"}, nil
	}
	n := fastNotifier(t, nil, NotifyConfig{Enabled: true}, nil, nil)
	n.o.Resolve = resolve
	n.o.Proxy = func(string) *url.URL { return nil }
	retry, reason := n.try(context.Background(), testJob("https://rebind.example/h"), []byte("{}"), "sha256=x")
	if retry || !strings.Contains(reason, "private") {
		t.Fatalf("a dial-time refusal must not be retried: retry=%v reason=%q", retry, reason)
	}
	for _, c := range []struct {
		host  string
		entry string
		want  bool
	}{
		{"fd00::1", "[fd00::1]", true},
		{"fd00::1", "FD00:0:0::1", true},
		{"hooks.internal", "Hooks.Internal.", true},
		{"hooks.internal", "other.internal", false},
		{"", "", false},
	} {
		if got := hostListed(c.host, []string{c.entry}); got != c.want {
			t.Errorf("hostListed(%q, %q) = %v", c.host, c.entry, got)
		}
	}
}
