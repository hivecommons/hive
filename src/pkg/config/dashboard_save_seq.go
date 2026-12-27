package config

import "sync/atomic"

var dashboardSaveSeq atomic.Uint64

// MarkDashboardSave records that someone is changing the dashboard section
// through the dashboard. Call it before changing the live config, so a config
// reload that is waiting for the governor pass keeps the change instead of
// replacing it with the older file.
func MarkDashboardSave() { dashboardSaveSeq.Add(1) }

// DashboardSaveSeq reports how many such changes this process has seen.
func DashboardSaveSeq() uint64 { return dashboardSaveSeq.Load() }
