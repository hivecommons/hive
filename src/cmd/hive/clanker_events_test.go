package main

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// Tests for the clanker-requested webhook queue (hivecommons/hive#23935): one
// evaluation per PR no matter how many deliveries name it, a bounded queue,
// and the delivery's event and actor carried to the worker.

func TestClankerEventQueue_DedupesByPR(t *testing.T) {
	ran := make(chan string, 4)
	q := newClankerEventQueue(func(_ context.Context, repo string, number int, _ github.ClankerEvent, _ string) {
		ran <- repo + "#" + itoa(number)
	})
	if !q.Enqueue("o/r", 7, "opened", "a") {
		t.Fatal("first enqueue was refused")
	}
	if q.Enqueue("o/r", 7, "reopened", "a") {
		t.Fatal("a second delivery for the same PR was queued")
	}
}

func TestClankerEventQueue_CarriesEventAndSender(t *testing.T) {
	type seen struct {
		event  github.ClankerEvent
		sender string
	}
	got := make(chan seen, 1)
	q := newClankerEventQueue(func(_ context.Context, _ string, _ int, event github.ClankerEvent, sender string) {
		got <- seen{event: event, sender: sender}
	})
	q.Enqueue("o/r", 9, "reopened", "maintainer")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Run(ctx)
	select {
	case s := <-got:
		if s.event != github.ClankerEventReopened || s.sender != "maintainer" {
			t.Fatalf("event=%q sender=%q, want reopened/maintainer", s.event, s.sender)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not run the queued event")
	}
}

func TestClankerEventQueueIsBounded(t *testing.T) {
	// A worker that never drains: every slot fills, then Enqueue refuses.
	q := newClankerEventQueue(nil)
	queued := 0
	for n := 1; n <= clankerEventQueueDepth+50; n++ {
		if q.Enqueue("o/r", n, "opened", "") {
			queued++
		}
	}
	if queued != clankerEventQueueDepth {
		t.Fatalf("queued %d, want the queue depth %d", queued, clankerEventQueueDepth)
	}
}
