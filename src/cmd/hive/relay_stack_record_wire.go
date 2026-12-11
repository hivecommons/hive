package main

import (
	"sync"

	"github.com/hivecommons/hive/pkg/github"
)

var (
	relayStackRecordOnce   sync.Once
	relayStackRecordShared *github.RelayStackRecord
)

// sharedRelayStackRecord is the one process-wide record of verified
// contributor-relay PRs that may be stack prerequisites (#22903): the hub
// writes it at task_complete, and the scheduler's stack planners, the
// person's-PR base gate and the stack re-target read it.
func sharedRelayStackRecord() *github.RelayStackRecord {
	relayStackRecordOnce.Do(func() {
		relayStackRecordShared = github.NewRelayStackRecord(github.RelayStackRecordPath())
	})
	return relayStackRecordShared
}
