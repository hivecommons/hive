package main

import (
	"github.com/hivecommons/hive/pkg/notify"
)

// flowSummaryNotify wires the Flow panel's hourly summary to the notifier
// (hivecommons/hive#28750): low priority, the same channels every other
// notification goes through, and nothing before the notifier is built.
func (b *boot) flowSummaryNotify() func(title, message string) {
	return func(title, message string) {
		if b.notifier != nil {
			b.notifier.Send(title, message, notify.PriorityLow)
		}
	}
}
