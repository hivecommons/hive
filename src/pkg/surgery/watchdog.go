package surgery

import (
	"context"
	"fmt"
	"strconv"
	"time"
)

// Watchdog is the restore path that does not depend on the process that was
// drained (#21167). `hive config-surgery run` restores in a defer, but that
// defer dies with its pod: a SIGKILL, an evicted pod or the old ad-hoc
// "kubectl run a sleep pod" flow leaves the Deployment at 0 replicas with
// nobody to scale it back. The watchdog is meant to run on a schedule in its
// own workload (see src/deploy/k8s/surgery-watchdog-cronjob.yaml and the
// per-spoke CronJob) so it survives the hive, the hub and the surgery pod all
// being down.
//
// It finds the restore target on the Deployment annotations that Begin now
// writes before the drain, so it never needs to mount the data volume (which
// is ReadWriteOnce on self-hosted installs and cannot be mounted beside the
// hive). It is idempotent: it never scales a running hive down, and it only
// acts on a drained hive after the recorded surgery window has passed, so it
// does not race a still-running `config-surgery run`.
type Watchdog struct {
	scaler Scaler
	meta   DeploymentMeta
	store  *Store
	opts   Options
}

// WatchAction is what one watchdog pass decided to do.
type WatchAction string

const (
	// WatchRunning means the hive has replicas and there is nothing pending.
	WatchRunning WatchAction = "running"
	// WatchWaiting means the hive is drained inside its recorded window; a
	// still-running surgery owns the restore.
	WatchWaiting WatchAction = "waiting"
	// WatchRestored means the watchdog scaled the drained hive back up.
	WatchRestored WatchAction = "restored"
	// WatchCleared means a stale surgery record was consumed without scaling
	// (the hive was already running).
	WatchCleared WatchAction = "cleared"
	// WatchAlert means the hive is at 0 replicas with no recorded restore
	// target. This is what a deliberately paused hive looks like too, so the
	// watchdog reports it and never guesses a replica count.
	WatchAlert WatchAction = "alert"
)

// Observation is the result of one watchdog pass.
type Observation struct {
	Deployment    string
	Namespace     string
	Replicas      int32
	PriorReplicas int32
	WindowEnd     time.Time
	SurgeryID     string
	Action        WatchAction
	Detail        string
}

// NewWatchdog builds a watchdog for one Deployment. store may be nil: the
// annotation mirror is enough, and the file marker is then not consulted.
func NewWatchdog(scaler Scaler, store *Store, opts Options) *Watchdog {
	opts.applyDefaults()
	w := &Watchdog{scaler: scaler, store: store, opts: opts}
	if m, ok := scaler.(DeploymentMeta); ok {
		w.meta = m
	}
	return w
}

// Check performs one pass. It is safe to call repeatedly and concurrently with
// a running `config-surgery run` (the window gate keeps it out until the
// recorded end). It returns an error only when it could not read or restore;
// a hive at 0 replicas with no target is reported as WatchAlert, not an error,
// so a caller can decide whether to page.
func (w *Watchdog) Check(ctx context.Context) (Observation, error) {
	obs := Observation{Deployment: w.opts.Deployment, Namespace: w.opts.Namespace}

	var anns map[string]string
	if w.meta != nil {
		a, err := w.meta.Annotations(ctx)
		if err != nil {
			return obs, fmt.Errorf("reading annotations of %s/%s: %w", obs.Namespace, obs.Deployment, err)
		}
		anns = a
	}

	var marker *Marker
	if w.store != nil {
		m, err := w.store.Load()
		if err != nil {
			// An unreadable marker must not stop the independent channel. Log
			// and fall through to the Deployment annotation.
			w.opts.Logger.Warn("config surgery watchdog: marker unreadable; using the Deployment annotations",
				"marker", w.store.Path(), "error", err)
		} else if m != nil && (m.Deployment == "" || m.Deployment == w.opts.Deployment) {
			marker = m
		}
	}

	obs.PriorReplicas, obs.WindowEnd, obs.SurgeryID = restoreTarget(anns, marker)

	current, err := w.scaler.Replicas(ctx)
	if err != nil {
		return obs, fmt.Errorf("reading replicas of %s/%s: %w", obs.Namespace, obs.Deployment, err)
	}
	obs.Replicas = current

	if current > 0 {
		if marker != nil || hasSurgeryAnnotations(anns) {
			w.consumeStale(ctx)
			obs.Action = WatchCleared
			obs.Detail = "hive is running; cleared a stale surgery record"
			return obs, nil
		}
		obs.Action = WatchRunning
		return obs, nil
	}

	// current == 0 from here on.
	if obs.PriorReplicas < 1 {
		obs.Action = WatchAlert
		obs.Detail = "deployment is at 0 replicas with no recorded restore target; a deliberate pause looks the same, so scale it up by hand if this was a lost surgery"
		return obs, nil
	}
	if !obs.WindowEnd.IsZero() && w.opts.Now().UTC().Before(obs.WindowEnd.UTC()) {
		obs.Action = WatchWaiting
		obs.Detail = fmt.Sprintf("drained inside its surgery window, which ends %s; the running surgery owns the restore",
			obs.WindowEnd.UTC().Format(time.RFC3339))
		return obs, nil
	}
	if err := scaleWithRetry(ctx, w.scaler, w.opts, obs.PriorReplicas); err != nil {
		return obs, fmt.Errorf("restoring %s/%s to %d replicas: %w", obs.Namespace, obs.Deployment, obs.PriorReplicas, err)
	}
	w.opts.Logger.Info("audit: config surgery watchdog restored a drained hive",
		"deployment", obs.Deployment, "namespace", obs.Namespace,
		"surgery_id", obs.SurgeryID, "replicas", obs.PriorReplicas)
	w.consumeStale(ctx)
	obs.Action = WatchRestored
	obs.Detail = fmt.Sprintf("window ended; scaled back to %d replicas", obs.PriorReplicas)
	return obs, nil
}

// consumeStale drops the marker and the annotations after the surgery is over.
// Both are best-effort: a leftover record on a running hive is cleared by the
// next pass, and must not mask a successful restore.
func (w *Watchdog) consumeStale(ctx context.Context) {
	if w.store != nil {
		if err := w.store.Remove(); err != nil {
			w.opts.Logger.Warn("config surgery watchdog: could not remove the marker", "marker", w.store.Path(), "error", err)
		}
	}
	if w.meta != nil {
		if err := w.meta.PatchAnnotations(ctx, nil, []string{
			AnnotationPriorReplicas, AnnotationWindowEnd, AnnotationSurgeryID,
		}); err != nil {
			w.opts.Logger.Warn("config surgery watchdog: could not clear the restore-target annotations",
				"deployment", w.opts.Deployment, "namespace", w.opts.Namespace, "error", err)
		}
	}
}

// restoreTarget prefers the marker (it is written first and is authoritative)
// and falls back to the Deployment annotations. A malformed annotation is
// treated as no target rather than an error: the watchdog must not crash-loop
// on a bad annotation while a hive is down.
func restoreTarget(anns map[string]string, marker *Marker) (int32, time.Time, string) {
	if marker != nil && marker.PriorReplicas >= 1 {
		return marker.PriorReplicas, marker.WindowEnd, marker.ID
	}
	// ParseInt with bitSize 32 bounds the value to int32 before the conversion,
	// and a replica count below 1 is rejected below, so the narrowing is safe.
	prior, err := strconv.ParseInt(anns[AnnotationPriorReplicas], 10, 32)
	if err != nil || prior < 1 {
		return 0, time.Time{}, anns[AnnotationSurgeryID]
	}
	var windowEnd time.Time
	if v := anns[AnnotationWindowEnd]; v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			windowEnd = t
		}
	}
	return int32(prior), windowEnd, anns[AnnotationSurgeryID] // #nosec G115 -- ParseInt bitSize 32 bounds prior to int32
}

func hasSurgeryAnnotations(anns map[string]string) bool {
	_, ok := anns[AnnotationPriorReplicas]
	return ok
}
