package main

import (
	"errors"

	"github.com/hivecommons/hive/pkg/config"
)

// submitConfigReload is the config watcher's callback. The governor loop
// holds cfgReloadMu for a whole tick (minutes on a busy spoke), so waiting
// for it starved hot-reload, and every save made from the in-memory config
// in the meantime (the tick's persistState, whose
// Config.ReconcilePausedAndSave rewrites hive.yaml) wrote the pre-reload
// config over the operator's edit (hivecommons/hive#17467). The reload is
// parked instead: applied now when the lock is free, otherwise by the holder
// at its next safe point, which is always before the tick's persist. Only the
// newest parked reload is applied; each one is a full file.
//
// Savers that run without cfgReloadMu (heartbeat callbacks, dashboard
// mutations, the pause callback) can still write the pre-reload config to
// hive.yaml while the reload is parked. config.SaveSeq() is recorded at park
// time so applyPendingReloadLocked can detect that and save the reloaded
// config back to disk.
func (b *boot) submitConfigReload(newCfg *config.Config) {
	b.pendingReloadMu.Lock()
	if b.pendingReload == nil {
		b.parkedSaveSeq = b.currentSaveSeq()
		b.parkedDashboardSeq = config.DashboardSaveSeq()
	}
	b.pendingReload = newCfg
	b.pendingReloadMu.Unlock()
	if !b.cfgReloadMu.TryLock() {
		if b.logger != nil {
			b.logger.Info("config reload deferred until the governor cycle reaches a safe point")
		}
		return
	}
	b.unlockCfg()
}

// lockCfg acquires cfgReloadMu and applies any parked reload, so the work
// that follows reads the newest config.
func (b *boot) lockCfg() {
	b.cfgReloadMu.Lock()
	b.applyPendingReloadLocked()
}

// unlockCfg applies any parked reload, publishes a sweep snapshot a save
// asked for, releases cfgReloadMu and fires the ACMM transitions those
// reloads caused. A reload or publish request parked after the last check
// but before the release (its TryLock failed against us) is picked up by the
// loop, so neither is ever stranded.
func (b *boot) unlockCfg() {
	for {
		b.applyPendingReloadLocked()
		transitions := b.pendingACMM
		b.pendingACMM = nil
		b.cfgReloadMu.Unlock()
		for _, t := range transitions {
			b.onACMMLevelChanged(t[0], t[1])
		}
		if !b.cfgWorkParked() || !b.cfgReloadMu.TryLock() {
			return
		}
	}
}

func (b *boot) hasPendingReload() bool {
	b.pendingReloadMu.Lock()
	defer b.pendingReloadMu.Unlock()
	return b.pendingReload != nil && b.reloadApply != nil
}

// cfgWorkParked reports work left for the next cfgReloadMu holder: a parked
// reload, or a sweep snapshot a config save asked for.
func (b *boot) cfgWorkParked() bool {
	return b.hasPendingReload() || b.sweepConfigStale.Load()
}

func (b *boot) currentSaveSeq() uint64 {
	if b.configSaveSeq != nil {
		return b.configSaveSeq()
	}
	return config.SaveSeq()
}

func (b *boot) saveReloadedConfig() error {
	if b.saveConfig != nil {
		return b.saveConfig()
	}
	return b.cfg.Save()
}

// applyPendingReloadLocked swaps in the parked reload, if any, then
// publishes the sweep snapshot if a config save asked for it while the lock
// was held (requestSweepConfigPublish). Caller holds cfgReloadMu.
//
// If any config save started while the reload was parked, hive.yaml now
// holds the pre-reload config, not the operator's edit. The reloaded config
// is saved back so disk matches memory; the save arms the watcher's SkipNext
// through the save observer, so it does not trigger another reload.
//
// A reload that holds only this hive's own earlier writes while newer saves
// have landed since it was read is dropped instead (#27780): applying it
// over those saves is what put a saved setting back to an older value
// minutes after it was changed.
func (b *boot) applyPendingReloadLocked() {
	defer b.publishRequestedSweepConfigLocked()
	if b.reloadApply == nil {
		return
	}
	b.pendingReloadMu.Lock()
	newCfg := b.pendingReload
	parkedSeq := b.parkedSaveSeq
	parkedDashboardSeq := b.parkedDashboardSeq
	b.pendingReload = nil
	b.pendingReloadMu.Unlock()
	if newCfg == nil {
		return
	}
	if b.cfg != nil && config.DashboardSaveSeq() != parkedDashboardSeq {
		// Someone saved dashboard settings while this reload waited. That
		// save is newer than the reload, so it wins for this section.
		newCfg.Dashboard = b.cfg.Dashboard
		if b.logger != nil {
			b.logger.Info("dashboard settings were saved while a config reload was pending; keeping them")
		}
	}
	// The load judged newCfg before the live dashboard section replaced its
	// own, and that save was judged against the running config, so the pair
	// can break the Quorum pod gate although each half passed (#27251). The
	// running config stays, and so does whatever is on disk.
	if err := newCfg.ValidateQuorumPodGate(); err != nil {
		if b.logger != nil {
			b.logger.Error("config reload refused; keeping the running config. Correct the setting named in the error and make the config edit again", "error", err)
		}
		return
	}
	// A reload that was read before newer saves of this hive (on a slow
	// volume, half way through one) holds only bytes this process wrote
	// before those saves. Applying it would put every setting saved since
	// back to an older value minutes later, so it is dropped instead
	// (hivecommons/hive#27780). A reload holding an operator's edit is
	// never superseded and keeps the #17467 treatment above.
	if newCfg.ReloadSupersededByProcessWrites() {
		if b.logger != nil {
			b.logger.Info("config reload dropped: it holds only this hive's own earlier writes and the files have moved on to newer saves")
		}
		return
	}
	prev, next := b.reloadApply(newCfg)
	if prev != next {
		b.pendingACMM = append(b.pendingACMM, [2]int{prev, next})
	}
	if seq := b.currentSaveSeq(); seq != parkedSeq {
		if b.logger != nil {
			b.logger.Info("config was saved while a reload was pending; saving the reloaded config back to disk",
				"saves_while_pending", seq-parkedSeq)
		}
		if err := b.saveReloadedConfig(); err != nil && b.logger != nil {
			b.logger.Error("failed to save reloaded config back to disk", "error", err)
		}
	}
}

// persistCycleLocked is a governor tick's persist, and the shutdown persist.
// persistState writes the governor snapshot and reach counters and ends in
// Config.ReconcilePausedAndSave, which rewrites hive.yaml from the in-memory
// config. Any parked reload is applied first, so the save writes the
// reloaded config rather than the one the tick started from, and the
// governor state is still saved this tick. A sweep snapshot a dashboard save
// asked for during the tick is published at the same point. Caller holds
// cfgReloadMu.
//
// A config file edited on disk that no reload has delivered yet (the watcher
// missed it, or its debounce has not fired) is reloaded here too, before the
// save (hivecommons/hive#19561). If it does not load, Save's own guard
// refuses to overwrite it, so the persist never reverts a hand edit.
func (b *boot) persistCycleLocked(persist func(*boot)) {
	b.applyPendingReloadLocked()
	b.reloadIfChangedOnDiskLocked()
	persist(b)
}

// reloadIfChangedOnDiskLocked reloads the config from disk when one of its
// layer files was changed by someone other than this process since it was
// last loaded or saved. Caller holds cfgReloadMu.
func (b *boot) reloadIfChangedOnDiskLocked() {
	if b.reloadApply == nil || b.cfg == nil {
		return
	}
	path, changed := b.cfg.ChangedOnDisk()
	if !changed {
		return
	}
	newCfg, err := b.loadConfigFromDiskClearOfSaves()
	if err != nil {
		if errors.Is(err, errConfigSaveInFlight) {
			if b.logger != nil {
				b.logger.Info("config file changed on disk but a save was writing the files while they were read; the reload is retried on the next cycle",
					"path", path)
			}
			return
		}
		if b.logger != nil {
			b.logger.Warn("config file changed on disk but does not load; the persist will not overwrite it",
				"path", path, "error", err)
		}
		return
	}
	if b.logger != nil {
		b.logger.Info("config file changed on disk since the last load or save; reloading it before the persist instead of overwriting it",
			"path", path)
	}
	prev, next := b.reloadApply(newCfg)
	if prev != next {
		b.pendingACMM = append(b.pendingACMM, [2]int{prev, next})
	}
}

// errConfigSaveInFlight is returned by loadConfigFromDiskClearOfSaves when a
// save of this process kept overlapping the read (hivecommons/hive#27780):
// the bytes on disk were a half-finished mixture of two saves and must not
// be loaded as a reload.
var errConfigSaveInFlight = errors.New("a config save was writing the files while they were read")

// loadConfigFromDiskClearOfSaves reads the config from disk only while no
// save of this process is writing the files. On errConfigSaveInFlight the
// caller should try again later; a persist that follows is still safe: its
// own save refuses to overwrite a file that holds someone else's edit.
func (b *boot) loadConfigFromDiskClearOfSaves() (*config.Config, error) {
	epoch := config.BeginConfigRead()
	if !epoch.Clear() {
		return nil, errConfigSaveInFlight
	}
	cfg, err := b.loadConfigFromDisk()
	if err != nil {
		return nil, err
	}
	if !epoch.Clear() {
		return nil, errConfigSaveInFlight
	}
	return cfg, nil
}

func (b *boot) loadConfigFromDisk() (*config.Config, error) {
	if b.loadConfigForReload != nil {
		return b.loadConfigForReload()
	}
	return config.LoadWithDashboardOverlay(b.configPath)
}
