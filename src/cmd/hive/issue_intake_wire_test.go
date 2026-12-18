package main

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/discord"
	"github.com/hivecommons/hive/pkg/intake"
)

type recordingIntakeFiler struct{ drafts []intake.Draft }

func (r *recordingIntakeFiler) FileIssue(_ context.Context, d intake.Draft) (intake.Filed, error) {
	r.drafts = append(r.drafts, d)
	return intake.Filed{Number: 7, URL: "https://github.com/acme/widgets/issues/7"}, nil
}

func intakeWireConfig() *config.Config {
	return &config.Config{
		Project: config.ProjectConfig{Org: "acme", PrimaryRepo: "widgets", IssueFilter: config.IssueFilterConfig{RequireLabels: []string{"triage/accepted"}}},
		Notifications: config.NotificationsConfig{Discord: &config.DiscordConfig{
			BotToken:     "tok",
			AllowedUsers: []string{"owner-1", "reader-2", "second-owner:owner"},
			IssueIntake:  []config.IssueIntakeBinding{{ChannelID: "chan-A"}},
		}},
	}
}

func TestIssueIntakeWire_OwnerFilesReaderIsSilent(t *testing.T) {
	filer := &recordingIntakeFiler{}
	svc, err := newIssueIntakeService(intakeWireConfig(), filer, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil || svc == nil {
		t.Fatalf("newIssueIntakeService: svc=%v err=%v", svc, err)
	}
	handle := discordIntakeHandler(svc)
	ctx := context.Background()

	reply := handle(ctx, discord.InboundMessage{ChannelID: "chan-A", MessageID: "1", AuthorID: "owner-1", AuthorName: "alice", Text: "feat: dark mode"})
	if reply == "" || len(filer.drafts) != 1 {
		t.Fatalf("owner message: reply=%q drafts=%d", reply, len(filer.drafts))
	}
	d := filer.drafts[0]
	if d.Repo != "acme/widgets" || len(d.Labels) != 1 || d.Labels[0] != "triage/accepted" {
		t.Errorf("draft = %+v, want project defaults applied", d)
	}

	reply = handle(ctx, discord.InboundMessage{ChannelID: "chan-A", MessageID: "2", AuthorID: "reader-2", Text: "feat: nope"})
	if reply != "" || len(filer.drafts) != 1 {
		t.Fatalf("read-role user must be silently refused: reply=%q drafts=%d", reply, len(filer.drafts))
	}

	reply = handle(ctx, discord.InboundMessage{ChannelID: "chan-A", MessageID: "3", AuthorID: "second-owner", Text: "fix: also an owner"})
	if reply == "" || len(filer.drafts) != 2 {
		t.Fatalf("explicit owner role must file: reply=%q drafts=%d", reply, len(filer.drafts))
	}
}

func TestIssueIntakeWire_NoBindingsMeansNoService(t *testing.T) {
	cfg := intakeWireConfig()
	cfg.Notifications.Discord.IssueIntake = nil
	svc, err := newIssueIntakeService(cfg, &recordingIntakeFiler{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil || svc != nil {
		t.Fatalf("expected nil service when nothing is bound, got %v, %v", svc, err)
	}
}
