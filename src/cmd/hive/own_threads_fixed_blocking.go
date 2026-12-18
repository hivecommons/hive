package main

import (
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// ownBlockingNotesSwitch is review.own_threads.resolve_fixed_blocking as the
// review planner and the merge lanes both read it (hivecommons/hive#21666,
// #21694). While it is on, every review prompt asks the reviewer to re-check
// the hive's open blocking notes, and the merge lanes may resolve such a
// note once its thread is outdated and the hive's review of the current
// head approved. An approval asked for before the prompts carried that
// request says nothing about those notes, so the lanes count only reviews
// asked for at or after since.
//
// since is the first time this process read the setting on, and it is
// cleared whenever a read finds it off. The planner reads it on every
// planning pass before it builds any prompt, so a review asked for at or
// after since was built with the request in it. since is kept in memory
// only: after a restart, reviews asked for before it no longer count and a
// note waits for a new review or a person. That errs towards leaving a note
// open.
type ownBlockingNotesSwitch struct {
	mu    sync.Mutex
	since time.Time
}

// fixedBlockingNotes is the process-wide switch both readers share.
var fixedBlockingNotes ownBlockingNotesSwitch

// observe reads the setting from cfg at now. It reports whether the setting
// is on and, when it is, since.
func (s *ownBlockingNotesSwitch) observe(cfg *config.Config, now time.Time) (bool, time.Time) {
	on := cfg != nil && cfg.Review.OwnThreads.ResolveFixedBlocking
	s.mu.Lock()
	defer s.mu.Unlock()
	if !on {
		s.since = time.Time{}
		return false, time.Time{}
	}
	if s.since.IsZero() {
		s.since = now
	}
	return true, s.since
}

// on is observe at the current time, for the review planner.
func (s *ownBlockingNotesSwitch) on(cfg *config.Config) bool {
	on, _ := s.observe(cfg, time.Now())
	return on
}

// laneSwitch and laneVerifiedSince are the two automerge.Options readers
// (ResolveFixedBlockingOwnThreads, FixedBlockingOwnThreadsVerifiedSince).
// The setting is hive-wide, so repo is not consulted.
func (s *ownBlockingNotesSwitch) laneSwitch(cfg *config.Config) func(string) bool {
	return func(string) bool { return s.on(cfg) }
}

func (s *ownBlockingNotesSwitch) laneVerifiedSince(cfg *config.Config) func(string) time.Time {
	return func(string) time.Time {
		_, since := s.observe(cfg, time.Now())
		return since
	}
}
