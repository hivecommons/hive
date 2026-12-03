package main

import (
	"context"
	"time"

	"github.com/hivecommons/hive/pkg/datajanitor"
	"github.com/hivecommons/hive/pkg/surgery"
)

// bootSurgeryRecoverTimeout bounds the boot-time consumption of a pending
// config-surgery marker. Boot must not stall on an unreachable API server: an
// incomplete recovery keeps the marker and a later start or an explicit
// `hive config-surgery restore` retries it.
const bootSurgeryRecoverTimeout = 30 * time.Second

// bootSurgeryRecover consumes a marker left by an interrupted break-glass
// config surgery (hivecommons/hive#21167). A hive that boots with a marker
// and no running Deployment cannot happen (a pod implies replicas >= 1), so in
// practice this either restores a neighbour that drained the volume or clears
// a stale marker after someone scaled the hive back up. Both are idempotent.
func (b *boot) bootSurgeryRecover() {
	store := surgery.NewFileStore(datajanitor.DefaultDataRoot)
	marker, err := store.Load()
	if err != nil {
		b.logger.Warn("config surgery marker unreadable; leaving it in place",
			"marker", store.Path(), "error", err)
		return
	}
	if marker == nil {
		return
	}
	scaler, err := surgery.NewInClusterScaler(surgery.DefaultDeployment)
	if err != nil {
		// Native/Podman hives have no Deployment to restore. Keep the marker
		// so a Kubernetes instance sharing the volume can still consume it.
		b.logger.Warn("config surgery marker present but this process is not in a cluster; not consuming it",
			"marker", store.Path(), "surgery_id", marker.ID, "error", err)
		return
	}
	opts := surgery.DefaultOptions()
	opts.Deployment = scaler.Deployment
	opts.Namespace = scaler.Namespace
	opts.Logger = b.logger
	c := surgery.NewController(store, scaler, opts)
	ctx, cancel := context.WithTimeout(context.Background(), bootSurgeryRecoverTimeout)
	defer cancel()
	outcome, err := c.Recover(ctx)
	if err != nil {
		b.logger.Warn("config surgery recovery incomplete; marker kept for the next attempt",
			"marker", store.Path(), "surgery_id", marker.ID, "error", err)
		return
	}
	b.logger.Info("config surgery recovery",
		"outcome", string(outcome), "marker", store.Path(), "surgery_id", marker.ID)
}
