// Package surgery makes the break-glass config-surgery drain reversible
// (hivecommons/hive#21167).
//
// Config surgery used to be an ad-hoc operator flow: scale the hive Deployment
// to 0, start a temporary pod with the data volume mounted, edit the persisted
// config, then scale the Deployment back up by hand. Twice on 2026-12-02/03 the
// last step never happened — the temporary pod exited (or was never told) and
// the hive stayed at replicas=0, serving 503 until a human noticed.
//
// This package makes the drain own its restore:
//
//   - Before scaling down, Begin writes a durable marker onto the data volume
//     (/data/.config-surgery.json) holding the replica count to restore.
//   - Run always restores in a defer, with a bounded, retried scale-up, even
//     when the edit fails or its context is cancelled.
//   - The marker is consumed by the next process that starts (Recover) or by
//     an explicit `hive config-surgery restore`, so a crash, a killed pod or a
//     lost defer still leaves a path back to the prior replica count.
//   - A marker that is still present refuses a second surgery, so two drains
//     cannot overlap and lose the first one's restore target.
//   - Begin mirrors the target onto the Deployment's annotations, and Watchdog
//     (run from its own CronJob) restores a drained hive once the recorded
//     window has passed. This is the path that survives the drained process:
//     a defer dies with its pod, and a hive at 0 replicas has no process to
//     read the PVC marker.
//
// Restore is idempotent: if the Deployment is already at or above the recorded
// count it only clears the marker, and it never scales a running hive down.
package surgery

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/hivecommons/hive/pkg/atomicfile"
)

const (
	// MarkerFileName is the durable marker on the data volume (the hive PVC).
	// It is dot-prefixed so it does not collide with config files and is easy
	// to spot in `ls -a /data`.
	MarkerFileName = ".config-surgery.json"

	// MarkerVersion is the on-disk schema version. Load refuses an unknown
	// version rather than guessing what an older or newer marker means.
	MarkerVersion = 1

	// DefaultDeployment is the Deployment name the hive ships with, and the
	// only one the in-cluster self-upgrade RBAC patches (deployments/scale in
	// the hive-self-upgrade Role).
	DefaultDeployment = "hive"

	// DefaultWindow bounds how long a drain is expected to last. It is
	// recorded in the marker for operators and for a future watchdog; the
	// restore itself does not depend on the window having passed.
	DefaultWindow = 30 * time.Minute

	// DefaultAttempts is how many times a scale is tried before giving up.
	DefaultAttempts = 4

	// DefaultBackoff is the pause between scale attempts.
	DefaultBackoff = 2 * time.Second

	// DefaultRestoreTimeout bounds the whole restore, measured from a fresh
	// context so a cancelled edit context cannot also cancel the restore.
	DefaultRestoreTimeout = 3 * time.Minute

	// AnnotationPriorReplicas, AnnotationWindowEnd and AnnotationSurgeryID
	// mirror the marker onto the Deployment object itself. The file marker alone
	// is not enough: a hive that is drained has no process to read it, and a
	// watchdog that must mount the data volume cannot run on a ReadWriteOnce
	// PVC while the hive holds it. The Deployment annotation is visible to any
	// process with get on deployments, needs no volume, and survives the pod
	// that started the surgery (#21167).
	AnnotationPriorReplicas = "hive.io/config-surgery-prior-replicas"
	AnnotationWindowEnd     = "hive.io/config-surgery-window-end"
	AnnotationSurgeryID     = "hive.io/config-surgery-id"

	// markerFileMode is owner read/write; the marker names a deployment and a
	// replica count, not a secret.
	markerFileMode = 0o600
)

// Phase is where a surgery is in its life cycle.
type Phase string

const (
	// PhaseDraining means the marker is written but the scale-down has not
	// been confirmed yet. A crash here is safe: Recover sees the marker, and
	// if the Deployment is still running it only clears the marker.
	PhaseDraining Phase = "draining"
	// PhaseEditing means the Deployment is at 0 and the edit is in progress
	// (or was interrupted); a restore is owed.
	PhaseEditing Phase = "editing"
)

// Marker is the durable record of an in-flight surgery. It lives on the data
// volume so it survives the process, the pod and the node.
type Marker struct {
	Version       int       `json:"version"`
	ID            string    `json:"id"`
	Deployment    string    `json:"deployment"`
	Namespace     string    `json:"namespace"`
	PriorReplicas int32     `json:"prior_replicas"`
	StartedAt     time.Time `json:"started_at"`
	WindowEnd     time.Time `json:"window_end"`
	Phase         Phase     `json:"phase"`
}

// Scaler reads and writes the replica count of one Deployment. It is an
// interface so the controller can be tested without a cluster; the in-cluster
// implementation is K8sScaler.
type Scaler interface {
	Replicas(ctx context.Context) (int32, error)
	Scale(ctx context.Context, replicas int32) error
}

// DeploymentMeta reads and writes annotations on the Deployment object. It is
// the side-channel the independent watchdog uses: the restore target lives on
// the Deployment, not only on the data volume, so a hive at 0 replicas can be
// restored without a surviving hive process and without mounting the PVC.
// K8sScaler implements it; a Scaler that does not is still usable, only
// without the watchdog mirror.
type DeploymentMeta interface {
	// Annotations returns the Deployment's annotations (empty when there are
	// none).
	Annotations(ctx context.Context) (map[string]string, error)
	// PatchAnnotations sets each key in set and deletes each key in remove,
	// leaving every other annotation untouched.
	PatchAnnotations(ctx context.Context, set map[string]string, remove []string) error
}

// ErrSurgeryPending is returned by Begin while a marker exists. Callers can
// test it with errors.Is to say "restore the pending surgery first".
var ErrSurgeryPending = errors.New("a config surgery is already pending")

// Store is the durable marker location. The zero value is unusable; construct
// one with NewFileStore.
type Store struct {
	path string
}

// NewFileStore returns a Store rooted at dataDir, the hive's data volume.
func NewFileStore(dataDir string) *Store {
	return &Store{path: filepath.Join(dataDir, MarkerFileName)}
}

// Path is the marker's absolute path, for logs and operator messages.
func (s *Store) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

// Load reads the marker. A missing file is (nil, nil) — the common case, not
// an error. A malformed or future-version marker is an error, because
// silently ignoring it could lose a restore target.
func (s *Store) Load() (*Marker, error) {
	if s == nil || s.path == "" {
		return nil, errors.New("surgery: marker store has no path")
	}
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading config surgery marker %s: %w", s.path, err)
	}
	var m Marker
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parsing config surgery marker %s: %w", s.path, err)
	}
	if m.Version != MarkerVersion {
		return nil, fmt.Errorf("config surgery marker %s has version %d, this hive understands %d",
			s.path, m.Version, MarkerVersion)
	}
	return &m, nil
}

// Save writes the marker atomically (temp file + rename + directory sync) so a
// crash mid-write cannot leave a truncated marker that blocks recovery.
func (s *Store) Save(m *Marker) error {
	if s == nil || s.path == "" {
		return errors.New("surgery: marker store has no path")
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding config surgery marker: %w", err)
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return fmt.Errorf("creating marker directory: %w", err)
	}
	if err := atomicfile.WriteFile(s.path, data, markerFileMode); err != nil {
		return fmt.Errorf("writing config surgery marker %s: %w", s.path, err)
	}
	atomicfile.SyncDir(filepath.Dir(s.path))
	return nil
}

// Remove deletes the marker. A missing file is success.
func (s *Store) Remove() error {
	if s == nil || s.path == "" {
		return errors.New("surgery: marker store has no path")
	}
	if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("removing config surgery marker %s: %w", s.path, err)
	}
	return nil
}

// Options configures a Controller. Use DefaultOptions and override fields.
type Options struct {
	// Deployment and Namespace identify the Deployment being drained.
	Deployment string
	Namespace  string
	// Window is recorded as the expected end of the surgery.
	Window time.Duration
	// Attempts and Backoff bound the scale retries.
	Attempts int
	Backoff  time.Duration
	// RestoreTimeout bounds the restore Run performs in its defer.
	RestoreTimeout time.Duration
	// Now and Sleep are seams for tests.
	Now   func() time.Time
	Sleep func(context.Context, time.Duration)
	// NewID is a seam for tests; the default returns a random hex ID.
	NewID func() string
	// Logger receives the audit lines; nil means slog.Default().
	Logger *slog.Logger
}

// DefaultOptions returns the production defaults.
func DefaultOptions() Options {
	return Options{
		Deployment:     DefaultDeployment,
		Window:         DefaultWindow,
		Attempts:       DefaultAttempts,
		Backoff:        DefaultBackoff,
		RestoreTimeout: DefaultRestoreTimeout,
		Now:            time.Now,
		Sleep:          sleepContext,
		NewID:          newID,
	}
}

func (o *Options) applyDefaults() {
	d := DefaultOptions()
	if o.Deployment == "" {
		o.Deployment = d.Deployment
	}
	if o.Window <= 0 {
		o.Window = d.Window
	}
	if o.Attempts <= 0 {
		o.Attempts = d.Attempts
	}
	if o.Backoff <= 0 {
		o.Backoff = d.Backoff
	}
	if o.RestoreTimeout <= 0 {
		o.RestoreTimeout = d.RestoreTimeout
	}
	if o.Now == nil {
		o.Now = d.Now
	}
	if o.Sleep == nil {
		o.Sleep = d.Sleep
	}
	if o.NewID == nil {
		o.NewID = d.NewID
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
}

func sleepContext(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func newID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("surgery-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// Controller owns the drain/restore life cycle for one Deployment.
type Controller struct {
	store  *Store
	scaler Scaler
	opts   Options
}

// NewController wires a marker store to the Deployment scaler.
func NewController(store *Store, scaler Scaler, opts Options) *Controller {
	opts.applyDefaults()
	return &Controller{store: store, scaler: scaler, opts: opts}
}

// Status returns the pending marker, or nil when no surgery is pending.
func (c *Controller) Status() (*Marker, error) { return c.store.Load() }

// meta returns the Deployment annotation channel when the scaler provides one.
func (c *Controller) meta() DeploymentMeta {
	if m, ok := c.scaler.(DeploymentMeta); ok {
		return m
	}
	return nil
}

// annotateTarget mirrors the restore target onto the Deployment. It must run
// BEFORE the drain: once the Deployment is at 0 the only processes that could
// read the PVC marker are gone, and the watchdog's whole job is to find the
// target on the Deployment itself.
func (c *Controller) annotateTarget(ctx context.Context, m *Marker) error {
	meta := c.meta()
	if meta == nil {
		c.opts.Logger.Warn("config surgery: scaler cannot record the restore target on the Deployment; an independent watchdog will not see it",
			"deployment", m.Deployment, "namespace", m.Namespace, "surgery_id", m.ID)
		return nil
	}
	err := meta.PatchAnnotations(ctx, map[string]string{
		AnnotationPriorReplicas: strconv.Itoa(int(m.PriorReplicas)),
		AnnotationWindowEnd:     m.WindowEnd.UTC().Format(time.RFC3339),
		AnnotationSurgeryID:     m.ID,
	}, nil)
	if err != nil {
		return fmt.Errorf("recording the restore target on %s/%s: %w", m.Namespace, m.Deployment, err)
	}
	return nil
}

// clearTarget removes the mirror. It is idempotent and best-effort: a leftover
// annotation on a running Deployment is harmless (the watchdog clears it), so a
// failed cleanup must not turn a successful restore into an error.
func (c *Controller) clearTarget(ctx context.Context) {
	meta := c.meta()
	if meta == nil {
		return
	}
	if err := meta.PatchAnnotations(ctx, nil, []string{
		AnnotationPriorReplicas, AnnotationWindowEnd, AnnotationSurgeryID,
	}); err != nil {
		c.opts.Logger.Warn("config surgery: could not clear the restore-target annotations; the watchdog will clear them on its next pass",
			"deployment", c.opts.Deployment, "namespace", c.opts.Namespace, "error", err)
	}
}

// Begin records the current replica count, writes the durable marker and then
// scales the Deployment to 0. It refuses to start while another marker exists
// (ErrSurgeryPending), and it never records 0 as the restore target: a
// Deployment that is already drained has no known prior count, and a surgery
// started there would "restore" to 0 and recreate this bug.
func (c *Controller) Begin(ctx context.Context) (*Marker, error) {
	existing, err := c.store.Load()
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, fmt.Errorf("%w: %s/%s drained at %s by surgery %s (phase %s, window ends %s); run `hive config-surgery restore` first",
			ErrSurgeryPending, existing.Namespace, existing.Deployment,
			existing.StartedAt.UTC().Format(time.RFC3339), existing.ID, existing.Phase,
			existing.WindowEnd.UTC().Format(time.RFC3339))
	}
	prior, err := c.scaler.Replicas(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading replicas of %s/%s: %w", c.opts.Namespace, c.opts.Deployment, err)
	}
	if prior <= 0 {
		return nil, fmt.Errorf("refusing config surgery: %s/%s already has %d replicas, so there is no prior count to restore",
			c.opts.Namespace, c.opts.Deployment, prior)
	}
	now := c.opts.Now().UTC()
	m := &Marker{
		Version:       MarkerVersion,
		ID:            c.opts.NewID(),
		Deployment:    c.opts.Deployment,
		Namespace:     c.opts.Namespace,
		PriorReplicas: prior,
		StartedAt:     now,
		WindowEnd:     now.Add(c.opts.Window),
		Phase:         PhaseDraining,
	}
	if err := c.store.Save(m); err != nil {
		return nil, err
	}
	c.opts.Logger.Info("audit: config surgery draining hive",
		"deployment", m.Deployment, "namespace", m.Namespace,
		"surgery_id", m.ID, "prior_replicas", m.PriorReplicas,
		"window_end", m.WindowEnd.Format(time.RFC3339))
	if err := c.annotateTarget(ctx, m); err != nil {
		// Refuse to drain without the on-Deployment mirror: the independent
		// watchdog would have no target to restore, which is exactly the hole
		// #21167 left open. Drop the marker so no surgery is left pending.
		_ = c.store.Remove()
		return nil, err
	}
	if err := c.scale(ctx, 0); err != nil {
		// The drain did not complete. Try to put the Deployment back and drop
		// the marker; if that also fails, keep the marker so the next start
		// (or `hive config-surgery restore`) can finish the job.
		_, restoreErr := c.restore(ctx)
		if restoreErr == nil {
			_ = c.store.Remove()
		}
		return nil, fmt.Errorf("scaling %s/%s to 0: %w (restore: %v)",
			c.opts.Namespace, c.opts.Deployment, err, restoreErr)
	}
	m.Phase = PhaseEditing
	if err := c.store.Save(m); err != nil {
		// The drain already happened; a stale "draining" phase is harmless to
		// Restore, so do not undo the surgery. Report it.
		c.opts.Logger.Warn("config surgery marker phase update failed; restore still owed",
			"surgery_id", m.ID, "error", err)
	}
	return m, nil
}

// Restore returns the Deployment to the marker's recorded replica count and
// then removes the marker. It is idempotent: with no marker it does nothing,
// and a Deployment already at or above the recorded count is left alone (it is
// never scaled down). On a failed scale the marker is kept so a later attempt
// can retry. The bool reports whether a scale-up was actually issued.
func (c *Controller) Restore(ctx context.Context) (bool, error) {
	m, err := c.store.Load()
	if err != nil {
		return false, err
	}
	if m == nil {
		// The marker file lives on the data volume; an operator running this
		// from a pod without that volume still needs a working restore. Fall
		// back to the Deployment annotation mirror.
		m = c.markerFromAnnotations(ctx)
		if m == nil {
			return false, nil
		}
	}
	if m.Deployment != "" && m.Deployment != c.opts.Deployment {
		return false, fmt.Errorf("pending surgery is for deployment %s but this hive is %s; refusing to touch it",
			m.Deployment, c.opts.Deployment)
	}
	if m.Namespace != "" && c.opts.Namespace != "" && m.Namespace != c.opts.Namespace {
		return false, fmt.Errorf("pending surgery is for namespace %s but this hive is %s; refusing to touch it",
			m.Namespace, c.opts.Namespace)
	}
	return c.restoreMarker(ctx, m)
}

// markerFromAnnotations rebuilds the restore target from the Deployment when
// the volume marker is unavailable. A missing or malformed annotation is nil,
// not an error: there is simply nothing to restore.
func (c *Controller) markerFromAnnotations(ctx context.Context) *Marker {
	meta := c.meta()
	if meta == nil {
		return nil
	}
	anns, err := meta.Annotations(ctx)
	if err != nil {
		c.opts.Logger.Warn("config surgery: could not read the Deployment annotations for a restore",
			"deployment", c.opts.Deployment, "namespace", c.opts.Namespace, "error", err)
		return nil
	}
	prior, windowEnd, id := restoreTarget(anns, nil)
	if prior < 1 {
		return nil
	}
	return &Marker{
		Version:       MarkerVersion,
		ID:            id,
		Deployment:    c.opts.Deployment,
		Namespace:     c.opts.Namespace,
		PriorReplicas: prior,
		WindowEnd:     windowEnd,
		Phase:         PhaseEditing,
	}
}

func (c *Controller) restore(ctx context.Context) (bool, error) {
	m, err := c.store.Load()
	if err != nil || m == nil {
		return false, err
	}
	return c.restoreMarker(ctx, m)
}

func (c *Controller) restoreMarker(ctx context.Context, m *Marker) (bool, error) {
	target := m.PriorReplicas
	if target < 1 {
		target = 1
	}
	current, err := c.scaler.Replicas(ctx)
	if err != nil {
		return false, fmt.Errorf("reading replicas before restore: %w", err)
	}
	if current >= target {
		if current > 0 {
			c.opts.Logger.Info("config surgery restore: hive already at or above the prior replica count, clearing marker",
				"surgery_id", m.ID, "deployment", m.Deployment, "current_replicas", current, "prior_replicas", target)
		}
		if err := c.store.Remove(); err != nil {
			return false, err
		}
		c.clearTarget(ctx)
		return false, nil
	}
	if err := c.scale(ctx, target); err != nil {
		return false, fmt.Errorf("restoring %s/%s to %d replicas (marker kept for retry): %w",
			c.opts.Namespace, c.opts.Deployment, target, err)
	}
	c.opts.Logger.Info("audit: config surgery restored hive",
		"deployment", m.Deployment, "namespace", m.Namespace,
		"surgery_id", m.ID, "replicas", target)
	if err := c.store.Remove(); err != nil {
		// The scale landed; the marker is now stale but Restore is idempotent
		// and will only clear it next time. Surface the error.
		c.clearTarget(ctx)
		return true, err
	}
	c.clearTarget(ctx)
	return true, nil
}

// Outcome says what Recover did.
type Outcome string

const (
	// OutcomeNone means there was no pending surgery.
	OutcomeNone Outcome = "none"
	// OutcomeRestored means the Deployment was at 0 and was scaled back up.
	OutcomeRestored Outcome = "restored"
	// OutcomeCleared means the Deployment was already running, so the stale
	// marker was consumed without touching replicas.
	OutcomeCleared Outcome = "cleared"
)

// Recover consumes a pending marker at process start. When the Deployment is
// still at 0 it performs the restore; when it is already running (someone
// scaled it back, or the drain never landed) it only clears the marker. A
// missing marker is OutcomeNone. It never scales a running hive down.
func (c *Controller) Recover(ctx context.Context) (Outcome, error) {
	m, err := c.store.Load()
	if err != nil {
		return OutcomeNone, err
	}
	if m == nil {
		return OutcomeNone, nil
	}
	if m.Deployment != "" && m.Deployment != c.opts.Deployment {
		return OutcomeNone, fmt.Errorf("pending surgery is for deployment %s but this hive is %s; leaving it alone",
			m.Deployment, c.opts.Deployment)
	}
	current, err := c.scaler.Replicas(ctx)
	if err != nil {
		return OutcomeNone, fmt.Errorf("reading replicas while recovering surgery %s: %w", m.ID, err)
	}
	if current > 0 {
		c.opts.Logger.Warn("consuming stale config surgery marker: hive is already running",
			"surgery_id", m.ID, "deployment", m.Deployment, "current_replicas", current,
			"prior_replicas", m.PriorReplicas)
		if err := c.store.Remove(); err != nil {
			return OutcomeNone, err
		}
		c.clearTarget(ctx)
		return OutcomeCleared, nil
	}
	scaled, err := c.restore(ctx)
	if err != nil {
		return OutcomeNone, err
	}
	if scaled {
		return OutcomeRestored, nil
	}
	// restore found the Deployment already at the target (or could not read a
	// useful count) and consumed the marker.
	return OutcomeCleared, nil
}

// Run performs one surgery: Begin, run edit, then always Restore. The restore
// uses a fresh bounded context, so an edit that fails, panics or has its
// context cancelled still gets the full retry budget. The returned error joins
// the edit error and any restore error.
func Run(ctx context.Context, c *Controller, edit func(context.Context) error) (runErr error) {
	if _, err := c.Begin(ctx); err != nil {
		return err
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.Background(), c.opts.RestoreTimeout)
		defer cancel()
		if _, err := c.Restore(rctx); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("config surgery restore failed: %w", err))
		}
	}()
	if edit == nil {
		return nil
	}
	return edit(ctx)
}

// scale issues Scale with the bounded retry policy, retrying only the error
// itself (the caller decides whether the result is acceptable). It stops early
// when the context is done.
func (c *Controller) scale(ctx context.Context, replicas int32) error {
	return scaleWithRetry(ctx, c.scaler, c.opts, replicas)
}

// scaleWithRetry is the shared bounded retry used by the controller and the
// watchdog. It stops early when the context is done.
func scaleWithRetry(ctx context.Context, scaler Scaler, opts Options, replicas int32) error {
	var err error
	for attempt := 0; attempt < opts.Attempts; attempt++ {
		if attempt > 0 {
			opts.Sleep(ctx, opts.Backoff)
		}
		if cerr := ctx.Err(); cerr != nil {
			if err != nil {
				return errors.Join(err, cerr)
			}
			return cerr
		}
		if err = scaler.Scale(ctx, replicas); err == nil {
			return nil
		}
		opts.Logger.Warn("config surgery scale attempt failed",
			"deployment", opts.Deployment, "namespace", opts.Namespace,
			"replicas", replicas, "attempt", attempt+1, "attempts", opts.Attempts, "error", err)
	}
	return err
}
