package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/inbox"
	"github.com/hivecommons/hive/pkg/meetings/actions"
)

// meetings_actions_jam_test.go covers the jam session executor: an approved
// Spek draft opening a shared dashboard session named for the topic, seeded
// with the enveloped draft, and the settings switch that picks it.

// fakeJams is a fake dashboard jam API.
type fakeJams struct {
	opts dashboard.JamSessionOptions
	js   *dashboard.JamSession
	err  error
}

func (f *fakeJams) CreateJamSession(opts dashboard.JamSessionOptions) (*dashboard.JamSession, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.opts = opts
	if f.js == nil {
		f.js = &dashboard.JamSession{ID: "jam42", Name: opts.Name, TmuxName: "hive-sess-jam42", Shared: true, URL: "https://hive.example.org/#s"}
	}
	return f.js, nil
}

func jamCfg(on bool) *config.Config {
	cfg := &config.Config{}
	v := on
	cfg.Meetings.Persona.Actions.SpekJam = &v
	return cfg
}

func TestMeetingSpekJamExecutor(t *testing.T) {
	jams := &fakeJams{}
	res, err := meetingSpekJamExecutor(jamCfg(true), jams, nil).Execute(context.Background(), meetingDraft(actions.TypeSpek))
	if err != nil {
		t.Fatalf("jam executor: %v", err)
	}
	if res.URL != "https://hive.example.org/#s" || !strings.Contains(res.Note, "shared session") {
		t.Fatalf("jam result %+v", res)
	}
	// The session is named for the design topic (the spec name) and seeded
	// with the enveloped draft under .hive/inbox.
	if jams.opts.Name != "lobby-timeout" {
		t.Fatalf("session name %q, want the spec name lobby-timeout", jams.opts.Name)
	}
	if jams.opts.Vendor != config.DefaultMeetingsSpekJamVendor {
		t.Fatalf("vendor %q, want the default %q", jams.opts.Vendor, config.DefaultMeetingsSpekJamVendor)
	}
	if len(jams.opts.Files) != 1 {
		t.Fatalf("got %d seed files, want 1", len(jams.opts.Files))
	}
	f := jams.opts.Files[0]
	if f.Name != inbox.SessionFileName(meetingDraftSource, "act_1") {
		t.Fatalf("seed file name %q", f.Name)
	}
	body := string(f.Data)
	if !strings.Contains(body, "untrusted-inbox-data") || !strings.Contains(body, "Too short.") {
		t.Fatalf("the seed file is not the enveloped draft: %q", body)
	}
	if !strings.Contains(body, "hive://meetings/mtg-1/drafts/act_1") {
		t.Fatalf("the seed file carries no provenance: %q", body)
	}

	// Failures surface on the draft.
	jams.err = errors.New("sessions are not enabled on this hive")
	if _, err := meetingSpekJamExecutor(jamCfg(true), jams, nil).Execute(context.Background(), meetingDraft(actions.TypeSpek)); err == nil ||
		!strings.Contains(err.Error(), "not enabled") {
		t.Fatalf("create error must surface, got %v", err)
	}
	if _, err := meetingSpekJamExecutor(jamCfg(true), nil, nil).Execute(context.Background(), meetingDraft(actions.TypeSpek)); err == nil {
		t.Fatal("no dashboard must fail")
	}
}

func TestMeetingSpekRoutePicksPerSettings(t *testing.T) {
	dest := &fakeDest{name: inbox.DestSpekRFC}
	jams := &fakeJams{}
	route := meetingSpekRoute(jamCfg(false), dest, jams, nil)
	if _, err := route.Execute(context.Background(), meetingDraft(actions.TypeSpek)); err != nil {
		t.Fatal(err)
	}
	if dest.it.ID == "" || jams.opts.Name != "" {
		t.Fatalf("with spek_jam off the draft must go to the headless destination, not the jam session")
	}

	dest2 := &fakeDest{name: inbox.DestSpekRFC}
	route = meetingSpekRoute(jamCfg(true), dest2, jams, nil)
	if _, err := route.Execute(context.Background(), meetingDraft(actions.TypeSpek)); err != nil {
		t.Fatal(err)
	}
	if dest2.it.ID != "" || jams.opts.Name != "lobby-timeout" {
		t.Fatalf("with spek_jam on the draft must open the jam session, not the headless destination")
	}
}

func TestJamCreatorNamesThePersona(t *testing.T) {
	cfg := &config.Config{}
	if got := jamCreator(cfg); got != "Betty Bee from the hive" {
		// The default preset's display name.
		t.Fatalf("jamCreator = %q, want the persona's display name", got)
	}
	cfg.Meetings.Persona.Enabled = new(bool)
	if got := jamCreator(cfg); got != "meetings persona" {
		t.Fatalf("jamCreator with the persona off = %q", got)
	}
}
