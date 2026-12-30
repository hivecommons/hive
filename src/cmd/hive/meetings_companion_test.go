package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/meetings"
)

// companionStubQuorum is stubQuorum plus the companion routes; joins start
// live companion meetings.
type companionStubQuorum struct {
	stubQuorum
	gap     bool
	textOff bool
	speech  []string
}

func (q *companionStubQuorum) Join(context.Context, meetings.JoinArgs) (meetings.JoinResult, error) {
	return meetings.JoinResult{MeetingID: "qc", Platform: meetings.PlatformCompanion, State: meetings.StateLive}, nil
}

func (q *companionStubQuorum) CompanionAudio(_ context.Context, _, _ string, seq int, _ []byte) (meetings.CompanionChunk, error) {
	if q.gap {
		return meetings.CompanionChunk{}, &meetings.ChunkGapError{Expected: 2}
	}
	return meetings.CompanionChunk{Seq: seq}, nil
}

func (q *companionStubQuorum) CompanionSegment(_ context.Context, _, _ string, seq int, _ meetings.CompanionTextSegment) (meetings.CompanionChunk, error) {
	if q.gap {
		return meetings.CompanionChunk{}, &meetings.ChunkGapError{Expected: 2}
	}
	// textOff is a Quorum with QUORUM_COMPANION_TEXT_SEGMENTS off: it
	// answers 404, which the client maps to meetings.ErrNotFound.
	if q.textOff {
		return meetings.CompanionChunk{}, meetings.ErrNotFound
	}
	return meetings.CompanionChunk{Seq: seq}, nil
}

func (q *companionStubQuorum) CompanionOutbox(context.Context, string, int64) (meetings.CompanionPage, error) {
	return meetings.CompanionPage{Lines: []meetings.CompanionLine{{Seq: 1, Text: "consent"}}, NextSeq: 1}, nil
}

func (q *companionStubQuorum) CompanionSpeech(_ context.Context, nativeID string, clipID int64, status, reason string) (meetings.CompanionSpeechReport, error) {
	q.speech = append(q.speech, fmt.Sprintf("%s/%d/%s/%s", nativeID, clipID, status, reason))
	return meetings.CompanionSpeechReport{ID: clipID, Accepted: true}, nil
}

func TestMeetingsDashboardCompanion(t *testing.T) {
	store, err := meetings.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	q := &companionStubQuorum{stubQuorum: stubQuorum{events: make(chan meetings.Event, 8)}}
	mgr, err := meetings.NewManager(meetings.Options{Store: store, Quorum: q, ConsentText: "consent"})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	d := &meetingsDashboard{mgr: mgr}
	ctx := context.Background()

	info, ok := d.CompanionInfo().(companionInfo)
	if !ok || info.ConsentVersion != meetings.CompanionConsentVersion || info.SampleRate != meetings.CompanionSampleRate || len(info.Channels) != 2 {
		t.Fatalf("info = %+v", d.CompanionInfo())
	}
	if _, err := d.StartCompanion(ctx, dashboard.CompanionStartRequest{ConsentVersion: "old", ConsentAttested: true}, "ana"); !errors.Is(err, dashboard.ErrMeetingInvalid) {
		t.Fatalf("old consent = %v", err)
	}
	v, err := d.StartCompanion(ctx, dashboard.CompanionStartRequest{
		Title: "Standup", App: "zoom", ConsentVersion: meetings.CompanionConsentVersion, ConsentAttested: true,
	}, "ana")
	if err != nil {
		t.Fatal(err)
	}
	mt, ok := v.(meetings.Meeting)
	if !ok || mt.Platform != meetings.PlatformCompanion {
		t.Fatalf("start = %+v", v)
	}
	if _, err := d.CompanionAudio(ctx, mt.ID, "ana", false, "mic", 0, []byte{0, 0}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.CompanionAudio(ctx, mt.ID, "bob", false, "mic", 0, nil); !errors.Is(err, dashboard.ErrMeetingForbidden) {
		t.Fatalf("other user = %v", err)
	}
	q.gap = true
	var gap *dashboard.CompanionGapError
	if _, err := d.CompanionAudio(ctx, mt.ID, "ana", false, "call", 5, nil); !errors.As(err, &gap) || gap.Expected != 2 {
		t.Fatalf("gap = %v", err)
	}
	q.gap = false

	// Text segments (QUORUM_COMPANION_TEXT_SEGMENTS, #25916): relayed like
	// audio, with the same ownership and error mapping. A Quorum with the
	// feature off answers 404, which reads as meeting-not-found so the
	// companion stops sending text.
	speechEnd := int64(1900)
	seg := dashboard.CompanionSegmentRequest{StartMS: 1200, EndMS: 2100, SpeechEndMS: &speechEnd, Text: "hello Betty"}
	if res, err := d.CompanionSegment(ctx, mt.ID, "ana", false, "mic", 0, seg); err != nil || res.(meetings.CompanionChunk).Seq != 0 {
		t.Fatalf("segment = %+v, %v", res, err)
	}
	if _, err := d.CompanionSegment(ctx, mt.ID, "bob", false, "mic", 1, seg); !errors.Is(err, dashboard.ErrMeetingForbidden) {
		t.Fatalf("other user segment = %v", err)
	}
	bad := seg
	bad.EndMS = 100
	if _, err := d.CompanionSegment(ctx, mt.ID, "ana", false, "mic", 1, bad); !errors.Is(err, dashboard.ErrMeetingInvalid) {
		t.Fatalf("invalid segment = %v", err)
	}
	q.gap = true
	var segGap *dashboard.CompanionGapError
	if _, err := d.CompanionSegment(ctx, mt.ID, "ana", false, "call", 5, seg); !errors.As(err, &segGap) || segGap.Expected != 2 {
		t.Fatalf("segment gap = %v", err)
	}
	q.gap = false
	q.textOff = true
	if _, err := d.CompanionSegment(ctx, mt.ID, "ana", false, "mic", 1, seg); !errors.Is(err, dashboard.ErrMeetingNotFound) {
		t.Fatalf("feature off = %v", err)
	}
	q.textOff = false
	if r, err := d.CompanionReplies(ctx, mt.ID, "ana", false, 0); err != nil || r.(meetings.CompanionReplies).NextSeq != 1 {
		t.Fatalf("replies = %+v, %v", r, err)
	}
	if _, err := d.CompanionReplies(ctx, "mtg-missing", "ana", false, 0); !errors.Is(err, dashboard.ErrMeetingNotFound) {
		t.Fatalf("missing = %v", err)
	}

	// The spoken-clip report (#28571) is relayed like the other companion
	// routes, with the same ownership and error mapping.
	if v, err := d.CompanionSpeech(ctx, mt.ID, "ana", false, 7, meetings.CompanionSpeechPlayed, ""); err != nil ||
		v.(meetings.CompanionSpeechReport) != (meetings.CompanionSpeechReport{ID: 7, Accepted: true}) {
		t.Fatalf("speech = %+v, %v", v, err)
	}
	if _, err := d.CompanionSpeech(ctx, mt.ID, "bob", false, 7, meetings.CompanionSpeechPlayed, ""); !errors.Is(err, dashboard.ErrMeetingForbidden) {
		t.Fatalf("other user speech = %v", err)
	}
	if _, err := d.CompanionSpeech(ctx, mt.ID, "ana", false, 7, meetings.CompanionSpeechPlayed, "why"); !errors.Is(err, dashboard.ErrMeetingInvalid) {
		t.Fatalf("reason with played = %v", err)
	}
	if _, err := d.CompanionSpeech(ctx, "mtg-missing", "ana", false, 7, meetings.CompanionSpeechPlayed, ""); !errors.Is(err, dashboard.ErrMeetingNotFound) {
		t.Fatalf("speech missing = %v", err)
	}
	if len(q.speech) != 1 || q.speech[0] != "qc/7/played/" {
		t.Fatalf("speech reports = %v", q.speech)
	}
	if v, err := d.EndCompanion(ctx, mt.ID, "ana", false); err != nil || v.(meetings.Meeting).State != meetings.StateEnded {
		t.Fatalf("end = %+v, %v", v, err)
	}
	if _, err := d.EndCompanion(ctx, "mtg-missing", "ana", false); !errors.Is(err, dashboard.ErrMeetingNotFound) {
		t.Fatalf("end missing = %v", err)
	}

	plain := &meetingsDashboard{mgr: companionTestManager(t, &stubQuorum{events: make(chan meetings.Event, 1)})}
	if _, err := plain.StartCompanion(ctx, dashboard.CompanionStartRequest{ConsentVersion: meetings.CompanionConsentVersion, ConsentAttested: true}, "ana"); !errors.Is(err, dashboard.ErrMeetingUnavailable) {
		t.Fatalf("no companion quorum = %v", err)
	}
	if err := companionDashboardError(meetings.ErrNotCompanion); !errors.Is(err, dashboard.ErrMeetingInvalid) {
		t.Fatalf("not companion = %v", err)
	}
	if companionDashboardError(nil) != nil {
		t.Fatal("nil error")
	}
}

// TestMeetingsDashboardCompanionRecordingConsent checks that a hive
// configured with the recording-fixture consent variant
// (meetings.companion_consent, hivecommons/hive#25783) serves that variant's
// notice and version from GET /api/companion/info and refuses a start
// attesting the default notice.
func TestMeetingsDashboardCompanionRecordingConsent(t *testing.T) {
	store, err := meetings.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	q := &companionStubQuorum{stubQuorum: stubQuorum{events: make(chan meetings.Event, 8)}}
	mgr, err := meetings.NewManager(meetings.Options{
		Store: store, Quorum: q, ConsentText: "consent",
		CompanionConsent: meetings.CompanionConsentRecordingFixture,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	d := &meetingsDashboard{mgr: mgr}
	ctx := context.Background()

	info, ok := d.CompanionInfo().(companionInfo)
	if !ok || info.ConsentVersion != meetings.CompanionRecordingConsentVersion || info.ConsentText != meetings.CompanionRecordingConsentText {
		t.Fatalf("info = %+v", d.CompanionInfo())
	}
	if _, err := d.StartCompanion(ctx, dashboard.CompanionStartRequest{
		ConsentVersion: meetings.CompanionConsentVersion, ConsentAttested: true,
	}, "ana"); !errors.Is(err, dashboard.ErrMeetingInvalid) {
		t.Fatalf("default notice accepted = %v", err)
	}
	v, err := d.StartCompanion(ctx, dashboard.CompanionStartRequest{
		Title: "Fixture session", App: "zoom",
		ConsentVersion: meetings.CompanionRecordingConsentVersion, ConsentAttested: true,
	}, "ana")
	if err != nil {
		t.Fatal(err)
	}
	mt, ok := v.(meetings.Meeting)
	if !ok || mt.Companion == nil || mt.Companion.ConsentVersion != meetings.CompanionRecordingConsentVersion {
		t.Fatalf("start = %+v", v)
	}
}

func companionTestManager(t *testing.T, q meetings.Quorum) *meetings.Manager {
	t.Helper()
	store, err := meetings.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := meetings.NewManager(meetings.Options{Store: store, Quorum: q, ConsentText: "consent"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	return mgr
}
