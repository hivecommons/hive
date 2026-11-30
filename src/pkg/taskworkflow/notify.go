package taskworkflow

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux/upstreamproxy"
	"github.com/hivecommons/hive/pkg/keystore"
	"github.com/hivecommons/hive/pkg/netguard"
)

// Outbound run and step notification (design "Outbound notification",
// hivecommons/hive#20647).
//
// Off unless both the hive switch workflow.tasks.notify.enabled and a
// workflow's spec.notify.url are set, and a signing secret exists for the
// workflow. Each event is one JSON POST carrying run and step STATE only:
// ids, statuses, attempt numbers, fixed reason codes and timestamps. Never
// params, prompts, step results, agent output or credentials.
//
// The body is signed with HMAC-SHA256 under a per-workflow secret that hive
// generates, seals with the keystore, shows to the owner once and never
// logs or returns again: X-Hive-Signature-256: sha256=<hex>.
//
// The target is checked before every attempt and again at dial time
// (netguard.PinnedDialer): https only (plain http only to a loopback host),
// no credentials in the URL, no redirects followed, and no private,
// internal or link-local address unless the operator lists the host in
// workflow.tasks.notify.allowed_private_hosts. Cloud metadata addresses
// are refused even then. Delivery is bounded (timeout per attempt, a few
// retries with backoff), runs off the runner's goroutine, and its outcome is
// recorded on the run without changing the run's result.

// Notification events.
const (
	NotifyEventRunFinished  = "run.finished"
	NotifyEventStepFinished = "step.finished"
)

// Notification headers.
const (
	NotifyHeaderSignature = "X-Hive-Signature-256"
	NotifyHeaderEvent     = "X-Hive-Event"
	NotifyHeaderDelivery  = "X-Hive-Delivery"
	notifySignaturePrefix = "sha256="
	notifyUserAgent       = "hive-task-workflows/1"
	notifyContentType     = "application/json"
)

// NotifySecretPrefix marks a notification signing secret so it is
// recognisable to secret scanners.
const NotifySecretPrefix = "htwn_" // #nosec G101 -- a public marker prefix, not a credential

// NotifySchemaVersion is the version of NotifyPayload.
const NotifySchemaVersion = 1

// Delivery bounds.
const (
	// DefaultNotifyAttempts is the total tries per event, the first included.
	DefaultNotifyAttempts = 4
	// DefaultNotifyBackoff is the wait before the second try; it doubles.
	DefaultNotifyBackoff = 5 * time.Second
	// DefaultNotifyMaxBackoff caps the wait between tries.
	DefaultNotifyMaxBackoff = time.Minute
	// DefaultNotifyTimeout bounds one try, connect to last response byte.
	DefaultNotifyTimeout = 10 * time.Second
	// notifyQueueSize bounds events waiting for delivery; more are dropped
	// and recorded as dropped.
	notifyQueueSize = 256
	// notifyWorkers deliver in parallel so one slow receiver does not hold
	// every other workflow's events.
	notifyWorkers = 4
	// notifyMaxResponseBytes is how much of a response is read (and
	// discarded) so the connection can be reused.
	notifyMaxResponseBytes = 4 * 1024
	// maxNotifyRecords bounds the delivery records kept on one run.
	maxNotifyRecords = 50
	// notifySecretBytes is the secret's entropy.
	notifySecretBytes = 32
	// notifyDeliveryIDBytes is the delivery id's entropy.
	notifyDeliveryIDBytes = 12
	notifySecretsFile     = "notify-secrets.sealed" // #nosec G101 -- a file name
	notifySecretsSchema   = 1
	notifySecretsDirMode  = 0o700
)

// Delivery outcomes recorded on a run.
const (
	NotifyDelivered = "delivered"
	NotifyFailed    = "failed"
	NotifySkipped   = "skipped"
	NotifyDropped   = "dropped"
)

// Errors.
var (
	// ErrNotifyTarget is a target the private-target rules refuse.
	ErrNotifyTarget = errors.New("notification target refused")
	// ErrNoNotifySecret means no signing secret exists for the workflow.
	ErrNoNotifySecret = errors.New("no notification signing secret for this workflow")
)

// metadataHosts are cloud metadata names, refused whatever the allowlist.
var metadataHosts = map[string]bool{
	"metadata":                   true,
	"metadata.google.internal":   true,
	"metadata.goog":              true,
	"instance-data":              true,
	"instance-data.ec2.internal": true,
}

// metadataAddrs are cloud metadata addresses outside link-local space
// (link-local, which holds 169.254.169.254, is refused as a class).
var metadataAddrs = map[netip.Addr]bool{
	netip.MustParseAddr("fd00:ec2::254"):   true, // AWS IMDS over IPv6
	netip.MustParseAddr("100.100.100.200"): true, // Alibaba Cloud metadata
}

// NotifyRecord is one delivery outcome, kept on the run.
type NotifyRecord struct {
	DeliveryID string    `json:"delivery_id"`
	Event      string    `json:"event"`
	StepID     string    `json:"step_id,omitempty"`
	Outcome    string    `json:"outcome"`
	Attempts   int       `json:"attempts"`
	Reason     string    `json:"reason,omitempty"`
	At         time.Time `json:"at"`
}

// NotifyPayload is the JSON body of a notification. It carries state only.
type NotifyPayload struct {
	SchemaVersion int         `json:"schema_version"`
	Event         string      `json:"event"`
	DeliveryID    string      `json:"delivery_id"`
	SentAt        time.Time   `json:"sent_at"`
	Workflow      string      `json:"workflow"`
	Revision      int         `json:"revision"`
	RunID         string      `json:"run_id"`
	RunStatus     RunStatus   `json:"run_status"`
	Trigger       string      `json:"trigger"`
	CreatedAt     time.Time   `json:"created_at"`
	StartedAt     *time.Time  `json:"started_at,omitempty"`
	FinishedAt    *time.Time  `json:"finished_at,omitempty"`
	Step          *NotifyStep `json:"step,omitempty"`
	// Steps is every step's id and status, on run events.
	Steps []NotifyStep `json:"steps,omitempty"`
}

// NotifyStep is one step's state in a notification.
type NotifyStep struct {
	ID     string     `json:"id"`
	Status StepStatus `json:"status"`
	// Attempt is the number of the latest attempt (0: never started).
	Attempt int `json:"attempt"`
	// Reason is the latest attempt's fixed failure code, when it failed.
	Reason     string     `json:"reason,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// notifyReasons are the attempt reasons a payload may carry: fixed codes,
// never free text.
var notifyReasons = map[string]bool{
	ReasonReportedFailed: true, ReasonTimeout: true, ReasonNoReport: true, ReasonPreempted: true,
	ReasonAgentUnavailable: true, ReasonDeliveryFailed: true, ReasonPromptTooLong: true,
	ReasonRenderFailed: true, ReasonRunTimeout: true, ReasonCancelled: true,
}

func payloadStep(s StepRun) NotifyStep {
	out := NotifyStep{ID: s.ID, Status: s.Status}
	if a := s.current(); a != nil {
		out.Attempt = a.N
		out.FinishedAt = a.FinishedAt
		if a.Status == AttemptFailed || a.Status == AttemptCancelled {
			if notifyReasons[a.Reason] {
				out.Reason = a.Reason
			}
		}
	}
	return out
}

// BuildNotifyPayload renders the payload for a run event (step nil) or a
// step event.
func BuildNotifyPayload(r Run, step *StepRun, deliveryID string, now time.Time) NotifyPayload {
	p := NotifyPayload{
		SchemaVersion: NotifySchemaVersion,
		Event:         NotifyEventRunFinished,
		DeliveryID:    deliveryID,
		SentAt:        now.UTC(),
		Workflow:      r.Workflow,
		Revision:      r.Revision,
		RunID:         r.ID,
		RunStatus:     r.Status,
		Trigger:       r.Trigger.Kind,
		CreatedAt:     r.CreatedAt,
		StartedAt:     r.StartedAt,
		FinishedAt:    r.FinishedAt,
	}
	if step != nil {
		p.Event = NotifyEventStepFinished
		ns := payloadStep(*step)
		p.Step = &ns
		return p
	}
	for _, s := range r.Steps {
		p.Steps = append(p.Steps, payloadStep(s))
	}
	return p
}

// SignNotifyBody returns the X-Hive-Signature-256 value for body.
func SignNotifyBody(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return notifySignaturePrefix + hex.EncodeToString(mac.Sum(nil))
}

// VerifyNotifySignature is what a receiver does: recompute the HMAC of the
// raw body and compare in constant time.
func VerifyNotifySignature(secret string, body []byte, header string) bool {
	want := SignNotifyBody(secret, body)
	return hmac.Equal([]byte(want), []byte(strings.TrimSpace(header)))
}

// ---- secret store ----

// NotifySecretInfo describes a workflow's secret without revealing it.
type NotifySecretInfo struct {
	Workflow  string    `json:"workflow"`
	CreatedBy string    `json:"created_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type notifySecret struct {
	NotifySecretInfo
	Secret string `json:"secret"`
}

type notifySecretFile struct {
	SchemaVersion int            `json:"schema_version"`
	Secrets       []notifySecret `json:"secrets"`
}

// NotifySecretStore keeps per-workflow signing secrets in one
// keystore-sealed file. Only Create returns a secret, once.
type NotifySecretStore struct {
	path string
	now  func() time.Time
	mu   sync.Mutex
}

// NewNotifySecretStore returns the store in dir (the task workflow store
// directory).
func NewNotifySecretStore(dir string, now func() time.Time) *NotifySecretStore {
	if now == nil {
		now = time.Now
	}
	return &NotifySecretStore{path: filepath.Join(dir, notifySecretsFile), now: now}
}

func (s *NotifySecretStore) load() (*notifySecretFile, error) {
	b, err := keystore.ReadFile(context.Background(), s.path)
	if errors.Is(err, os.ErrNotExist) {
		return &notifySecretFile{SchemaVersion: notifySecretsSchema}, nil
	}
	if err != nil {
		return nil, err
	}
	var f notifySecretFile
	if err := json.Unmarshal(b, &f); err != nil {
		// The error names the field, never the content.
		return nil, errors.New("notification secrets: unreadable file")
	}
	return &f, nil
}

func (s *NotifySecretStore) save(f *notifySecretFile) error {
	f.SchemaVersion = notifySecretsSchema
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), notifySecretsDirMode); err != nil {
		return err
	}
	return keystore.WriteFile(context.Background(), s.path, b)
}

// Create generates a new secret for workflow, replacing any previous one,
// and returns it. This is the only call that returns a secret.
func (s *NotifySecretStore) Create(workflow, by string) (string, NotifySecretInfo, error) {
	if !idRe.MatchString(workflow) {
		return "", NotifySecretInfo{}, ErrNotFound
	}
	var raw [notifySecretBytes]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", NotifySecretInfo{}, err
	}
	secret := NotifySecretPrefix + base64.RawURLEncoding.EncodeToString(raw[:])
	info := NotifySecretInfo{Workflow: workflow, CreatedBy: by, CreatedAt: s.now().UTC()}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.load()
	if err != nil {
		return "", NotifySecretInfo{}, err
	}
	kept := f.Secrets[:0]
	for _, e := range f.Secrets {
		if e.Workflow != workflow {
			kept = append(kept, e)
		}
	}
	f.Secrets = append(kept, notifySecret{NotifySecretInfo: info, Secret: secret})
	if err := s.save(f); err != nil {
		return "", NotifySecretInfo{}, err
	}
	return secret, info, nil
}

// Info reports whether workflow has a secret, and when it was made.
func (s *NotifySecretStore) Info(workflow string) (NotifySecretInfo, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.load()
	if err != nil {
		return NotifySecretInfo{}, false, err
	}
	for _, e := range f.Secrets {
		if e.Workflow == workflow {
			return e.NotifySecretInfo, true, nil
		}
	}
	return NotifySecretInfo{}, false, nil
}

// Delete removes workflow's secret. Deleting a missing secret is not an
// error.
func (s *NotifySecretStore) Delete(workflow string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.load()
	if err != nil {
		return err
	}
	kept := f.Secrets[:0]
	for _, e := range f.Secrets {
		if e.Workflow != workflow {
			kept = append(kept, e)
		}
	}
	if len(kept) == len(f.Secrets) {
		return nil
	}
	f.Secrets = kept
	return s.save(f)
}

// secret returns workflow's signing secret, for the notifier only.
func (s *NotifySecretStore) secret(workflow string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.load()
	if err != nil {
		return "", err
	}
	for _, e := range f.Secrets {
		if e.Workflow == workflow {
			return e.Secret, nil
		}
	}
	return "", ErrNoNotifySecret
}

// ---- notifier ----

// NotifyConfig is the hive-wide switch and allowlist, read per event.
type NotifyConfig struct {
	Enabled bool
	// AllowedPrivateHosts are host names (or IP literals) the operator lets
	// notifications reach although they resolve to private addresses.
	AllowedPrivateHosts []string
}

// NotifierOptions build a Notifier.
type NotifierOptions struct {
	Secrets *NotifySecretStore
	Config  func() NotifyConfig
	// Record stores a delivery outcome on the run (Engine.RecordNotification).
	Record func(workflow, runID string, rec NotifyRecord)
	Logger *slog.Logger
	Now    func() time.Time
	// Resolve looks a host up. Nil means the system resolver.
	Resolve netguard.Resolver
	// Proxy returns the upstream proxy for a host, or nil to dial
	// directly. Nil means hive's configured upstream proxy.
	Proxy func(host string) *url.URL
	// Attempts, Backoff, MaxBackoff and Timeout override the defaults.
	Attempts   int
	Backoff    time.Duration
	MaxBackoff time.Duration
	Timeout    time.Duration
}

// Notifier delivers notifications off the runner's goroutine.
type Notifier struct {
	o     NotifierOptions
	queue chan notifyJob
}

type notifyJob struct {
	url      string
	payload  NotifyPayload
	workflow string
}

// NewNotifier returns a notifier; Start runs its workers.
func NewNotifier(o NotifierOptions) *Notifier {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Config == nil {
		o.Config = func() NotifyConfig { return NotifyConfig{} }
	}
	if o.Resolve == nil {
		o.Resolve = func(ctx context.Context, host string) ([]string, error) {
			return net.DefaultResolver.LookupHost(ctx, host)
		}
	}
	if o.Proxy == nil {
		o.Proxy = func(host string) *url.URL { return upstreamproxy.Default().ProxyFor(host) }
	}
	if o.Attempts <= 0 {
		o.Attempts = DefaultNotifyAttempts
	}
	if o.Backoff <= 0 {
		o.Backoff = DefaultNotifyBackoff
	}
	if o.MaxBackoff <= 0 {
		o.MaxBackoff = DefaultNotifyMaxBackoff
	}
	if o.Timeout <= 0 {
		o.Timeout = DefaultNotifyTimeout
	}
	return &Notifier{o: o, queue: make(chan notifyJob, notifyQueueSize)}
}

// Start runs the delivery workers until ctx is done.
func (n *Notifier) Start(ctx context.Context) {
	for i := 0; i < notifyWorkers; i++ {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case job := <-n.queue:
					n.deliver(ctx, job)
				}
			}
		}()
	}
}

// RunFinished is the Engine.OnRunFinished hook.
func (n *Notifier) RunFinished(r Run) { n.enqueue(r, nil) }

// StepFinished is the Engine.OnStepFinished hook.
func (n *Notifier) StepFinished(r Run, s StepRun) { n.enqueue(r, &s) }

// wants reports whether the workflow asked for this kind of event. No
// events listed means both.
func wants(spec *Notify, step bool) bool {
	if len(spec.Events) == 0 {
		return true
	}
	want := NotifyEventRun
	if step {
		want = NotifyEventStep
	}
	for _, e := range spec.Events {
		if e == want {
			return true
		}
	}
	return false
}

func (n *Notifier) enqueue(r Run, step *StepRun) {
	spec := r.Spec.Spec.Notify
	if spec == nil || strings.TrimSpace(spec.URL) == "" || !wants(spec, step != nil) {
		return
	}
	if !n.o.Config().Enabled {
		return
	}
	id, err := newDeliveryID()
	if err != nil {
		n.o.Logger.Warn("task workflow notify: no delivery id", "error", err)
		return
	}
	p := BuildNotifyPayload(r, step, id, n.o.Now())
	job := notifyJob{url: strings.TrimSpace(spec.URL), payload: p, workflow: r.Workflow}
	select {
	case n.queue <- job:
	default:
		n.record(job, NotifyDropped, 0, "notification queue full")
	}
}

func newDeliveryID() (string, error) {
	var b [notifyDeliveryIDBytes]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "d-" + hex.EncodeToString(b[:]), nil
}

func (n *Notifier) record(job notifyJob, outcome string, attempts int, reason string) {
	rec := NotifyRecord{DeliveryID: job.payload.DeliveryID, Event: job.payload.Event, Outcome: outcome, Attempts: attempts, Reason: reason, At: n.o.Now().UTC()}
	if job.payload.Step != nil {
		rec.StepID = job.payload.Step.ID
	}
	// Log the host only: a path or query can embed a receiver's token.
	n.o.Logger.Info("task workflow notification", "workflow", job.workflow, "run", job.payload.RunID, "event", rec.Event,
		"step", rec.StepID, "delivery", rec.DeliveryID, "host", netguard.URLHost(job.url), "outcome", outcome, "attempts", attempts, "reason", reason)
	if n.o.Record != nil {
		n.o.Record(job.workflow, job.payload.RunID, rec)
	}
}

// deliver sends one event with bounded retries.
func (n *Notifier) deliver(ctx context.Context, job notifyJob) {
	if n.o.Secrets == nil {
		n.record(job, NotifySkipped, 0, "signing secret unavailable")
		return
	}
	secret, err := n.o.Secrets.secret(job.workflow)
	if err != nil {
		reason := "no signing secret; create one for this workflow"
		if !errors.Is(err, ErrNoNotifySecret) {
			reason = "signing secret unavailable"
		}
		n.record(job, NotifySkipped, 0, reason)
		return
	}
	body, err := json.Marshal(job.payload)
	if err != nil {
		n.record(job, NotifyFailed, 0, "cannot encode payload")
		return
	}
	sig := SignNotifyBody(secret, body)
	wait := n.o.Backoff
	attempt := 0
	var reason string
	for attempt < n.o.Attempts {
		attempt++
		var retry bool
		retry, reason = n.try(ctx, job, body, sig)
		if reason == "" {
			n.record(job, NotifyDelivered, attempt, "")
			return
		}
		if !retry || attempt >= n.o.Attempts {
			break
		}
		select {
		case <-ctx.Done():
			n.record(job, NotifyFailed, attempt, "hive shutting down")
			return
		case <-time.After(wait):
		}
		wait *= 2
		if wait > n.o.MaxBackoff {
			wait = n.o.MaxBackoff
		}
	}
	n.record(job, NotifyFailed, attempt, reason)
}

// try makes one attempt. reason is "" on success; retry says whether
// another attempt could help.
func (n *Notifier) try(ctx context.Context, job notifyJob, body []byte, sig string) (retry bool, reason string) {
	cfg := n.o.Config()
	if !cfg.Enabled {
		return false, "notifications turned off"
	}
	u, allowPrivate, err := n.checkTarget(ctx, job.url, cfg)
	if err != nil {
		return false, err.Error()
	}
	ctx, cancel := context.WithTimeout(ctx, n.o.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return false, "cannot build request"
	}
	req.Header.Set("Content-Type", notifyContentType)
	req.Header.Set("User-Agent", notifyUserAgent)
	req.Header.Set(NotifyHeaderSignature, sig)
	req.Header.Set(NotifyHeaderEvent, job.payload.Event)
	req.Header.Set(NotifyHeaderDelivery, job.payload.DeliveryID)
	resp, err := n.client(allowPrivate).Do(req)
	if err != nil {
		// A refused address will be refused again; do not retry it.
		return !errors.Is(err, netguard.ErrRefused), deliveryError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, notifyMaxResponseBytes))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return false, ""
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return false, "redirect not followed (HTTP " + strconv.Itoa(resp.StatusCode) + ")"
	case resp.StatusCode == http.StatusRequestTimeout, resp.StatusCode == http.StatusTooManyRequests, resp.StatusCode >= 500:
		return true, "HTTP " + strconv.Itoa(resp.StatusCode)
	default:
		return false, "HTTP " + strconv.Itoa(resp.StatusCode)
	}
}

// deliveryError reduces a transport error to a reason without the URL (a
// *url.Error quotes it, and a path or query can carry a receiver token).
func deliveryError(err error) string {
	if errors.Is(err, netguard.ErrRefused) {
		return ErrNotifyTarget.Error() + ": private or internal address"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timed out"
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "timed out"
	}
	return "connection failed"
}

// client is a fresh client per attempt: no redirects, and every
// connection pinned to an address the target rules allow. The transport
// never uses http.ProxyFromEnvironment, because a proxy would resolve the
// name again and reopen the rebinding window. When hive's upstream proxy
// applies to the host, the connection is chained through it to the checked
// IP address (CONNECT ip:port), as inbox.LinkFetcher does.
func (n *Notifier) client(allowPrivate bool) *http.Client {
	dialer := netguard.PinnedDialer{
		Resolve: n.o.Resolve,
		Refuse: func(_ context.Context, target string) bool {
			host, _, err := net.SplitHostPort(target)
			if err != nil {
				return true
			}
			addr, ok := netguard.ParseHostLiteral(host)
			if !ok {
				return true
			}
			return refuseAddr(addr, allowPrivate)
		},
	}
	raw := &net.Dialer{Timeout: n.o.Timeout}
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		proxy := n.o.Proxy(host)
		if proxy == nil {
			return dialer.DialContext(ctx, network, addr)
		}
		targets, err := dialer.Targets(ctx, addr)
		if err != nil {
			return nil, err
		}
		return upstreamproxy.Dial(ctx, raw.DialContext, proxy, targets[0])
	}
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           dial,
		DisableKeepAlives:     true,
		TLSHandshakeTimeout:   n.o.Timeout,
		ResponseHeaderTimeout: n.o.Timeout,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   n.o.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// refuseAddr is the address rule: metadata and link-local always refused;
// other non-public addresses refused unless the host is allowlisted.
func refuseAddr(addr netip.Addr, allowPrivate bool) bool {
	addr = addr.Unmap()
	if metadataAddrs[addr] || netguard.DenyReason(addr) == netguard.ReasonLinkLocal {
		return true
	}
	if netguard.Denied(addr) {
		return !allowPrivate
	}
	return false
}

// CheckNotifyTarget applies the target rules to raw without resolving
// names: what the editor and the save path can tell an owner at once.
func CheckNotifyTarget(raw string, allowedPrivateHosts []string) error {
	_, _, err := targetShape(raw, allowedPrivateHosts)
	return err
}

// targetShape checks scheme, credentials and the host's literal class.
func targetShape(raw string, allowed []string) (*url.URL, bool, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return nil, false, fmt.Errorf("%w: not an absolute URL", ErrNotifyTarget)
	}
	if u.User != nil {
		return nil, false, fmt.Errorf("%w: credentials in the URL", ErrNotifyTarget)
	}
	if err := notifyURLScheme(u); err != nil {
		return nil, false, err
	}
	host := normalHost(u)
	allowPrivate := hostListed(host, allowed)
	if addr, ok := netguard.ParseHostLiteral(host); ok && refuseAddr(addr, allowPrivate) {
		return nil, false, fmt.Errorf("%w: private or internal address", ErrNotifyTarget)
	}
	if reason, literal := netguard.HostDenyReason(host); reason != "" && !literal && !allowPrivate {
		return nil, false, fmt.Errorf("%w: %s", ErrNotifyTarget, reason)
	}
	return u, allowPrivate, nil
}

// normalHost is u's host, lower case, without a trailing dot.
func normalHost(u *url.URL) string {
	return strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
}

// notifyURLScheme is the part of the target rules that needs no
// configuration: https (plain http only to a loopback host), and never a
// cloud metadata host name. Validation applies it when a spec is saved.
func notifyURLScheme(u *url.URL) error {
	host := normalHost(u)
	if metadataHosts[host] {
		return fmt.Errorf("%w: cloud metadata host", ErrNotifyTarget)
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		if loopbackHost(host) {
			return nil
		}
		return fmt.Errorf("%w: https is required (plain http only to a loopback host)", ErrNotifyTarget)
	}
	return fmt.Errorf("%w: https is required", ErrNotifyTarget)
}

// checkTarget is targetShape plus a resolution of the name (the dial
// re-checks every answer, so a rebinding name cannot slip through).
func (n *Notifier) checkTarget(ctx context.Context, raw string, cfg NotifyConfig) (*url.URL, bool, error) {
	u, allowPrivate, err := targetShape(raw, cfg.AllowedPrivateHosts)
	if err != nil {
		return nil, false, err
	}
	host := u.Hostname()
	if _, literal := netguard.ParseHostLiteral(host); literal {
		return u, allowPrivate, nil
	}
	answers, err := n.o.Resolve(ctx, host)
	if err != nil || len(answers) == 0 {
		return nil, false, fmt.Errorf("%w: host does not resolve", ErrNotifyTarget)
	}
	for _, a := range answers {
		addr, ok := netguard.ParseHostLiteral(a)
		if !ok || refuseAddr(addr, allowPrivate) {
			return nil, false, fmt.Errorf("%w: resolves to a private or internal address", ErrNotifyTarget)
		}
	}
	return u, allowPrivate, nil
}

func hostListed(host string, allowed []string) bool {
	if host == "" {
		return false
	}
	hostAddr, hostIsAddr := netguard.ParseHostLiteral(host)
	for _, a := range allowed {
		entry := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(a), "."))
		entry = strings.TrimSuffix(strings.TrimPrefix(entry, "["), "]")
		if entry == host {
			return true
		}
		if ea, ok := netguard.ParseHostLiteral(entry); ok && hostIsAddr && ea.Unmap() == hostAddr.Unmap() {
			return true
		}
	}
	return false
}

func loopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	addr, ok := netguard.ParseHostLiteral(host)
	return ok && addr.Unmap().IsLoopback()
}
