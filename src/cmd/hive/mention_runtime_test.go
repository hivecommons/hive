package main

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/mention"
)

type mentionRuntimePoller struct{ ch chan string }

func (p *mentionRuntimePoller) PollRepo(_ context.Context, repo string) { p.ch <- repo }

// TestMentionEventFuncGatesOnMentionsEnabled: the main GitHub App webhook
// feeds the mention pipeline only while github.mentions.enabled is on
// (hivecommons/hive#21459), and needs no standalone webhook_enabled.
func TestMentionEventFuncGatesOnMentionsEnabled(t *testing.T) {
	body := []byte(`{"action":"created","repository":{"full_name":"org/repo"}}`)
	poller := &mentionRuntimePoller{ch: make(chan string, 1)}
	b := &boot{cfg: &config.Config{}}
	hook := b.mentionEventFunc()

	b.cfg.GitHub.Mentions.Enabled = true
	if hook("issue_comment", body) {
		t.Fatal("hook scheduled a poll before the mention runtime built its receiver")
	}

	b.mentionEvents.Store(mention.NewVerifiedEventReceiver(poller, time.Millisecond, nil))
	b.cfg.GitHub.Mentions.Enabled = false
	if hook("issue_comment", body) {
		t.Fatal("hook scheduled a poll with github.mentions.enabled off")
	}

	b.cfg.GitHub.Mentions.Enabled = true
	if !hook("issue_comment", body) {
		t.Fatal("hook did not schedule a poll with github.mentions.enabled on")
	}
	select {
	case got := <-poller.ch:
		if got != "org/repo" {
			t.Fatalf("poll repo = %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("hook did not trigger a repo poll")
	}
}
