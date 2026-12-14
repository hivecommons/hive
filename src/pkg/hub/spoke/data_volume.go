package spoke

// DataVolumeTopDir describes a directory contributing to a stuck file guard.
type DataVolumeTopDir struct {
	Path    string `json:"path"`
	Files   int64  `json:"files"`
	Rule    string `json:"rule"`
	Partial bool   `json:"partial"`
}

// DataVolumeReport is the spoke's /data size as its data janitor last
// measured it (hivecommons/hive#20927). The hub uses it to warn on hives
// whose volume is filling and to find unclaimed slots holding stale data.
// A nil report means "unknown" (an older spoke or no measurement yet).
type DataVolumeReport struct {
	Bytes         int64   `json:"bytes"`
	Files         int64   `json:"files"`
	CapacityBytes int64   `json:"capacity_bytes,omitempty"`
	Percent       float64 `json:"percent,omitempty"`
	// GuardPercent is the spoke's size-guard threshold; GuardTripped is true
	// while Percent is at or over it.
	GuardPercent int  `json:"guard_percent,omitempty"`
	GuardTripped bool `json:"guard_tripped,omitempty"`
	// GuardFiles is the spoke's file-count guard (0 = disabled) and
	// GuardReason says which limit tripped: "bytes", "files" or
	// "bytes+files". Older spokes send neither and trip on bytes only.
	GuardFiles  int64  `json:"guard_files,omitempty"`
	GuardReason string `json:"guard_reason,omitempty"`
	// GuardStuck means an emergency run did not bring the file count below
	// the guard. GuardTopDirs identifies the largest contributing directories.
	GuardStuck   bool               `json:"guard_stuck,omitempty"`
	GuardTopDirs []DataVolumeTopDir `json:"guard_top_dirs,omitempty"`
	// LastRunFreedBytes and LastRunFreedFiles are what the most recent
	// janitor run freed (or would free, in dry-run mode).
	LastRunFreedBytes int64  `json:"last_run_freed_bytes,omitempty"`
	LastRunFreedFiles int64  `json:"last_run_freed_files,omitempty"`
	LastRunAt         string `json:"last_run_at,omitempty"`
	DryRun            bool   `json:"dry_run,omitempty"`
	// MeasuredAt (RFC3339) is when Bytes and Files were measured. The hub
	// only acts on a recent measurement.
	MeasuredAt string `json:"measured_at,omitempty"`
	// Source says how the spoke measured the volume: "cephfs", "statfs",
	// "statfs+walk" (files from the hive's own tree; bytes from statfs, or
	// from the tree on a bind-mounted subdirectory) or "walk". Older spokes
	// send nothing.
	Source string `json:"source,omitempty"`
	// RelabelApplies says whether per-file pod-start relabeling is relevant
	// to this volume. Nil means unknown (an older spoke sends nothing).
	RelabelApplies *bool `json:"relabel_applies,omitempty"`
}
