package meetings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeCompanionQuorum adds the companion routes to fakeQuorum.
type fakeCompanionQuorum struct {
	*fakeQuorum
	cmu           sync.Mutex
	chunks        []string
	audioErr      error
	segments      []string
	segmentErr    error
	speechReports []string
	speechErr     error
	lines         []CompanionLine
	tone          bool
	speech        *CompanionSpeech
	cancelSpeech  *int64
}

func (f *fakeCompanionQuorum) CompanionAudio(_ context.Context, nativeID, channel string, seq int, pcm []byte) (CompanionChunk, error) {
	f.cmu.Lock()
	defer f.cmu.Unlock()
	if f.audioErr != nil {
		return CompanionChunk{}, f.audioErr
	}
	f.chunks = append(f.chunks, nativeID+"/"+channel)
	return CompanionChunk{Seq: seq}, nil
}

func (f *fakeCompanionQuorum) CompanionSegment(_ context.Context, nativeID, channel string, seq int, seg CompanionTextSegment) (CompanionChunk, error) {
	f.cmu.Lock()
	defer f.cmu.Unlock()
	if f.segmentErr != nil {
		return CompanionChunk{}, f.segmentErr
	}
	end := ""
	if seg.SpeechEndMS != nil {
		end = strconv.FormatInt(*seg.SpeechEndMS, 10)
	}
	f.segments = append(f.segments, fmt.Sprintf("%s/%s/%d/%d-%d/%s/%s", nativeID, channel, seq, seg.StartMS, seg.EndMS, end, seg.Text))
	return CompanionChunk{Seq: seq}, nil
}

func (f *fakeCompanionQuorum) CompanionSpeech(_ context.Context, nativeID string, clipID int64, status, reason string) (CompanionSpeechReport, error) {
	f.cmu.Lock()
	defer f.cmu.Unlock()
	if f.speechErr != nil {
		return CompanionSpeechReport{}, f.speechErr
	}
	f.speechReports = append(f.speechReports, fmt.Sprintf("%s/%d/%s/%s", nativeID, clipID, status, reason))
	return CompanionSpeechReport{ID: clipID, Accepted: true}, nil
}

func (f *fakeCompanionQuorum) CompanionOutbox(_ context.Context, _ string, after int64) (CompanionPage, error) {
	f.cmu.Lock()
	defer f.cmu.Unlock()
	out := CompanionPage{NextSeq: after, Tone: f.tone, Speech: f.speech, CancelSpeech: f.cancelSpeech}
	f.tone, f.speech, f.cancelSpeech = false, nil, nil
	for _, l := range f.lines {
		if l.Seq > after {
			out.Lines = append(out.Lines, l)
			out.NextSeq = l.Seq
		}
	}
	return out, nil
}

func newCompanionFake() *fakeCompanionQuorum {
	q := newFakeQuorum()
	q.joinRes = JoinResult{MeetingID: "qc1", Platform: PlatformCompanion, State: StateLive}
	return &fakeCompanionQuorum{fakeQuorum: q}
}

func validStart() CompanionStart {
	return CompanionStart{Title: "Standup", App: "Zoom", ConsentVersion: CompanionConsentVersion, Attested: true, User: "ana"}
}

func waitConsent(t *testing.T, m *Manager, id string) Meeting {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mt, err := m.Get(id)
		if err == nil && mt.ConsentPostedAt != nil {
			return mt
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("consent notice never posted")
	return Meeting{}
}

func TestStartCompanionRecordsConsentAndPostsTheNoticeToTheOutbox(t *testing.T) {
	q := newCompanionFake()
	m := newTestManager(t, q, time.Minute)
	mt, err := m.StartCompanion(context.Background(), validStart())
	if err != nil {
		t.Fatal(err)
	}
	if mt.Platform != PlatformCompanion || mt.State != StateLive || mt.NativeID != "qc1" || mt.InvitedBy != "ana" {
		t.Fatalf("meeting = %+v", mt)
	}
	if mt.Companion == nil || mt.Companion.App != "zoom" || mt.Companion.ConsentVersion != CompanionConsentVersion || mt.Companion.AttestedBy != "ana" {
		t.Fatalf("companion info = %+v", mt.Companion)
	}
	q.mu.Lock()
	join := q.joins[0]
	q.mu.Unlock()
	if join.Platform != PlatformCompanion || join.HostName != "ana" || join.URL != "" || join.Voice {
		t.Fatalf("join args = %+v", join)
	}
	q.stream("qc1") <- Event{Type: EventState, MeetingID: "qc1", State: StateLive}
	waitConsent(t, m, mt.ID)
	if posts, _ := q.snapshot(); len(posts) == 0 || posts[0] != testConsent {
		t.Fatalf("posts = %v", posts)
	}
}

// newVariantManager is newTestManager with the companion consent variant set.
func newVariantManager(t *testing.T, q Quorum, variant string) *Manager {
	t.Helper()
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(Options{
		Store: st, Quorum: q, BotName: "hive (notes)", ConsentText: testConsent,
		CompanionConsent: variant,
		LobbyTimeout:     time.Minute, ReconnectMin: 5 * time.Millisecond, ReconnectMax: 20 * time.Millisecond,
		ConsentRetry: time.Millisecond, ResumeAttempts: 1, ResumeBackoff: time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	return m
}

// TestCompanionConsentNoticeVariants pins the notice resolution: the empty
// name is the default notice, the recording-fixture variant its own version
// and a text that names retention and fixture use, and nothing else resolves.
func TestCompanionConsentNoticeVariants(t *testing.T) {
	if v, text, ok := CompanionConsentNotice(""); !ok || v != CompanionConsentVersion || text != CompanionConsentText {
		t.Fatalf("default = %q, %q, %v", v, text, ok)
	}
	v, text, ok := CompanionConsentNotice(CompanionConsentRecordingFixture)
	if !ok || v != CompanionRecordingConsentVersion || text != CompanionRecordingConsentText {
		t.Fatalf("recording-fixture = %q, %q, %v", v, text, ok)
	}
	if v == CompanionConsentVersion {
		t.Fatal("the variant must carry its own version, or an attestation could not say which promise was made")
	}
	for _, want := range []string{"kept after the call", "test fixture", "CC BY 4.0", "names removed"} {
		if !strings.Contains(text, want) {
			t.Errorf("recording-fixture notice does not name %q: %q", want, text)
		}
	}
	if v, _, ok := CompanionConsentNotice("typo"); ok || v != "" {
		t.Fatalf("unknown variant = %q, %v", v, ok)
	}
}

// TestStartCompanionRecordingConsentVariant checks that a hive that selected
// the recording-fixture variant serves it: a start must acknowledge the
// variant's version (the default notice's version no longer works) and the
// meeting records the variant's version (#25783).
func TestStartCompanionRecordingConsentVariant(t *testing.T) {
	m := newVariantManager(t, newCompanionFake(), CompanionConsentRecordingFixture)
	ctx := context.Background()

	// The info the companion would fetch names the variant's notice.
	if v, text := m.CompanionConsentNotice(); v != CompanionRecordingConsentVersion || text != CompanionRecordingConsentText {
		t.Fatalf("notice = %q, %q", v, text)
	}
	// The default notice's version is no longer the current one.
	req := validStart()
	if _, err := m.StartCompanion(ctx, req); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("default version accepted = %v", err)
	}
	req.ConsentVersion = CompanionRecordingConsentVersion
	mt, err := m.StartCompanion(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if mt.Companion == nil || mt.Companion.ConsentVersion != CompanionRecordingConsentVersion {
		t.Fatalf("companion info = %+v", mt.Companion)
	}
}

// TestStartCompanionUnknownConsentVariant refuses a start on a manager
// configured with a notice variant no hive can serve, instead of silently
// downgrading the promise to the default notice.
func TestStartCompanionUnknownConsentVariant(t *testing.T) {
	m := newVariantManager(t, newCompanionFake(), "typo")
	if v, text := m.CompanionConsentNotice(); v != CompanionConsentVersion || text != CompanionConsentText {
		t.Fatalf("unknown variant fell back to %q, %q", v, text)
	}
	req := validStart()
	req.ConsentVersion = CompanionConsentVersion
	if _, err := m.StartCompanion(context.Background(), req); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("unknown variant accepted = %v", err)
	}
}

func TestStartCompanionRefusals(t *testing.T) {
	m := newTestManager(t, newCompanionFake(), time.Minute)
	ctx := context.Background()
	for name, mut := range map[string]func(*CompanionStart){
		"not attested":  func(r *CompanionStart) { r.Attested = false },
		"old notice":    func(r *CompanionStart) { r.ConsentVersion = "companion-1999" },
		"no user":       func(r *CompanionStart) { r.User = " " },
		"long title":    func(r *CompanionStart) { r.Title = string(make([]byte, companionTitleMax+1)) },
		"long app name": func(r *CompanionStart) { r.App = string(make([]byte, companionNameMax+1)) },
	} {
		req := validStart()
		mut(&req)
		if _, err := m.StartCompanion(ctx, req); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	plain := newTestManager(t, newFakeQuorum(), time.Minute)
	if _, err := plain.StartCompanion(ctx, validStart()); !errors.Is(err, ErrCompanionUnavailable) {
		t.Fatalf("no companion quorum: %v", err)
	}
	q := newCompanionFake()
	q.joinErr = &ToolError{Tool: "meeting.join", Code: CodePlatformUnavailable, Message: "no transcription"}
	failing := newTestManager(t, q, time.Minute)
	mt, err := failing.StartCompanion(ctx, validStart())
	if !IsCode(err, CodePlatformUnavailable) || mt.State != StateFailed {
		t.Fatalf("refused join = %+v, %v", mt, err)
	}
}

func TestCompanionAudioRepliesAndEnd(t *testing.T) {
	q := newCompanionFake()
	m := newTestManager(t, q, time.Minute)
	ctx := context.Background()
	mt, err := m.StartCompanion(ctx, validStart())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.CompanionAudio(ctx, mt.ID, "ana", false, CompanionChannelCall, 0, make([]byte, 640)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CompanionAudio(ctx, mt.ID, "bob", false, CompanionChannelMic, 0, nil); !errors.Is(err, ErrCompanionNotYours) {
		t.Fatalf("other user = %v", err)
	}
	if _, err := m.CompanionAudio(ctx, mt.ID, "owner", true, CompanionChannelMic, 0, nil); err != nil {
		t.Fatalf("owner = %v", err)
	}
	for name, call := range map[string]func() error{
		"bad channel": func() error { _, err := m.CompanionAudio(ctx, mt.ID, "ana", false, "video", 0, nil); return err },
		"negative": func() error {
			_, err := m.CompanionAudio(ctx, mt.ID, "ana", false, CompanionChannelMic, -1, nil)
			return err
		},
		"odd bytes": func() error {
			_, err := m.CompanionAudio(ctx, mt.ID, "ana", false, CompanionChannelMic, 1, []byte{1})
			return err
		},
		"too big": func() error {
			_, err := m.CompanionAudio(ctx, mt.ID, "ana", false, CompanionChannelMic, 1, make([]byte, CompanionMaxChunkBytes+2))
			return err
		},
	} {
		if err := call(); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	q.chunks = nil
	q.audioErr = &ChunkGapError{Expected: 3}
	var gap *ChunkGapError
	if _, err := m.CompanionAudio(ctx, mt.ID, "ana", false, CompanionChannelCall, 5, nil); !errors.As(err, &gap) || gap.Expected != 3 {
		t.Fatalf("gap = %v", err)
	}

	q.lines = []CompanionLine{{Seq: 1, Text: "consent"}, {Seq: 2, Text: "an answer"}}
	r, err := m.CompanionReplies(ctx, mt.ID, "ana", false, 1)
	if err != nil || len(r.Lines) != 1 || r.Lines[0].Text != "an answer" || r.NextSeq != 2 || r.State != StateLive {
		t.Fatalf("replies = %+v, %v", r, err)
	}
	if r, err := m.CompanionReplies(ctx, mt.ID, "ana", false, 9); err != nil || r.Lines == nil || len(r.Lines) != 0 || r.Tone {
		t.Fatalf("empty replies = %+v, %v", r, err)
	}
	// A listening tone Quorum holds for the window is passed through once.
	q.cmu.Lock()
	q.tone = true
	q.cmu.Unlock()
	if r, err := m.CompanionReplies(ctx, mt.ID, "ana", false, 2); err != nil || !r.Tone || len(r.Lines) != 0 {
		t.Fatalf("replies with a tone = %+v, %v", r, err)
	}
	if r, err := m.CompanionReplies(ctx, mt.ID, "ana", false, 2); err != nil || r.Tone {
		t.Fatalf("the tone is delivered once = %+v, %v", r, err)
	}

	ended, err := m.EndCompanion(ctx, mt.ID, "ana", false)
	if err != nil || ended.State != StateEnded || ended.StateReason != ReasonCompanionEnded {
		t.Fatalf("end = %+v, %v", ended, err)
	}
	// The lines Quorum still held are served once after the end (companion_tail.go).
	if r, err := m.CompanionReplies(ctx, mt.ID, "ana", false, 0); err != nil || r.State != StateEnded || len(r.Lines) != 2 || r.NextSeq != 2 {
		t.Fatalf("replies after end = %+v, %v", r, err)
	}
	if r, err := m.CompanionReplies(ctx, mt.ID, "ana", false, 2); err != nil || r.State != StateEnded || len(r.Lines) != 0 {
		t.Fatalf("replies after the last lines were fetched = %+v, %v", r, err)
	}
	if _, err := m.CompanionAudio(ctx, mt.ID, "ana", false, CompanionChannelCall, 0, nil); !errors.Is(err, ErrNotLive) {
		t.Fatalf("audio after end = %v", err)
	}
	if _, err := m.EndCompanion(ctx, "mtg-missing", "ana", false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing = %v", err)
	}
}

// TestCompanionTextSegments covers the text-segment relay
// (QUORUM_COMPANION_TEXT_SEGMENTS, hivecommons/hive#25916): validation,
// ownership, the gap answer and the not-live refusal mirror the audio
// route, and the utterance reaches Quorum unchanged.
func TestCompanionTextSegments(t *testing.T) {
	q := newCompanionFake()
	m := newTestManager(t, q, time.Minute)
	ctx := context.Background()
	mt, err := m.StartCompanion(ctx, validStart())
	if err != nil {
		t.Fatal(err)
	}
	speechEnd := int64(1900)
	seg := CompanionTextSegment{StartMS: 1200, EndMS: 2100, SpeechEndMS: &speechEnd, Text: "hello Betty"}
	if _, err := m.CompanionSegment(ctx, mt.ID, "ana", false, CompanionChannelMic, 3, seg); err != nil {
		t.Fatal(err)
	}
	if len(q.segments) != 1 || q.segments[0] != "qc1/mic/3/1200-2100/1900/hello Betty" {
		t.Fatalf("segments = %v", q.segments)
	}
	// Without speech_end_ms the field stays absent, not zero.
	plain := CompanionTextSegment{StartMS: 0, EndMS: 99, Text: "hi"}
	if _, err := m.CompanionSegment(ctx, mt.ID, "ana", false, CompanionChannelCall, 0, plain); err != nil {
		t.Fatal(err)
	}
	if q.segments[1] != "qc1/call/0/0-99//hi" {
		t.Fatalf("segment without speech_end_ms = %q", q.segments[1])
	}
	// The text seq counters are independent of the audio route's.
	if _, err := m.CompanionAudio(ctx, mt.ID, "ana", false, CompanionChannelMic, 0, nil); err != nil {
		t.Fatalf("audio after text = %v", err)
	}
	if _, err := m.CompanionSegment(ctx, mt.ID, "bob", false, CompanionChannelMic, 1, plain); !errors.Is(err, ErrCompanionNotYours) {
		t.Fatalf("other user = %v", err)
	}
	if _, err := m.CompanionSegment(ctx, mt.ID, "owner", true, CompanionChannelMic, 1, plain); err != nil {
		t.Fatalf("owner = %v", err)
	}
	for name, call := range map[string]func() error{
		"bad channel": func() error {
			_, err := m.CompanionSegment(ctx, mt.ID, "ana", false, "video", 0, plain)
			return err
		},
		"negative seq": func() error {
			_, err := m.CompanionSegment(ctx, mt.ID, "ana", false, CompanionChannelMic, -1, plain)
			return err
		},
		"end before start": func() error {
			_, err := m.CompanionSegment(ctx, mt.ID, "ana", false, CompanionChannelMic, 1, CompanionTextSegment{StartMS: 100, EndMS: 99, Text: "hi"})
			return err
		},
		"negative start": func() error {
			_, err := m.CompanionSegment(ctx, mt.ID, "ana", false, CompanionChannelMic, 1, CompanionTextSegment{StartMS: -1, EndMS: 99, Text: "hi"})
			return err
		},
		"negative speech end": func() error {
			end := int64(-1)
			_, err := m.CompanionSegment(ctx, mt.ID, "ana", false, CompanionChannelMic, 1, CompanionTextSegment{StartMS: 0, EndMS: 99, SpeechEndMS: &end, Text: "hi"})
			return err
		},
		"empty text": func() error {
			_, err := m.CompanionSegment(ctx, mt.ID, "ana", false, CompanionChannelMic, 1, CompanionTextSegment{StartMS: 0, EndMS: 99})
			return err
		},
		"long text": func() error {
			_, err := m.CompanionSegment(ctx, mt.ID, "ana", false, CompanionChannelMic, 1, CompanionTextSegment{StartMS: 0, EndMS: 99, Text: strings.Repeat("x", CompanionSegmentMaxChars+1)})
			return err
		},
	} {
		if err := call(); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if len(q.segments) != 3 {
		t.Fatalf("invalid segments reached Quorum: %v", q.segments)
	}
	// A gap answers the expected seq, like the audio route.
	q.segmentErr = &ChunkGapError{Expected: 7}
	var gap *ChunkGapError
	if _, err := m.CompanionSegment(ctx, mt.ID, "ana", false, CompanionChannelMic, 3, plain); !errors.As(err, &gap) || gap.Expected != 7 {
		t.Fatalf("gap = %v", err)
	}
	// A Quorum with QUORUM_COMPANION_TEXT_SEGMENTS off answers 404, which
	// reads as not found so the companion stops sending text.
	q.segmentErr = ErrNotFound
	if _, err := m.CompanionSegment(ctx, mt.ID, "ana", false, CompanionChannelMic, 1, plain); !errors.Is(err, ErrNotFound) {
		t.Fatalf("feature off = %v", err)
	}
	q.segmentErr = nil

	if _, err := m.CompanionSegment(ctx, "mtg-missing", "ana", false, CompanionChannelMic, 0, plain); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing = %v", err)
	}
	if _, err := m.EndCompanion(ctx, mt.ID, "ana", false); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CompanionSegment(ctx, mt.ID, "ana", false, CompanionChannelMic, 1, plain); !errors.Is(err, ErrNotLive) {
		t.Fatalf("segment after end = %v", err)
	}
}

// TestCompanionTextSegmentJSON pins the wire shape: the quorum route's
// {start_ms, end_ms, speech_end_ms?, text} with speech_end_ms absent unless
// the companion reported it.
func TestCompanionTextSegmentJSON(t *testing.T) {
	off, _ := json.Marshal(CompanionTextSegment{StartMS: 1200, EndMS: 2100, Text: "hi"})
	if want := `{"start_ms":1200,"end_ms":2100,"text":"hi"}`; string(off) != want {
		t.Fatalf("without speech_end_ms = %s, want %s", off, want)
	}
	speechEnd := int64(1900)
	on, _ := json.Marshal(CompanionTextSegment{StartMS: 1200, EndMS: 2100, SpeechEndMS: &speechEnd, Text: "hi"})
	if want := `{"start_ms":1200,"end_ms":2100,"speech_end_ms":1900,"text":"hi"}`; string(on) != want {
		t.Fatalf("with speech_end_ms = %s, want %s", on, want)
	}
}

// TestCompanionRepliesRelaySpeechAndCancelSpeech checks that speech and
// cancel_speech reach the companion window unchanged when Quorum sends them
// and are absent when it does not, while lines, next_seq, tone and state are
// untouched.
func TestCompanionRepliesRelaySpeechAndCancelSpeech(t *testing.T) {
	q := newCompanionFake()
	m := newTestManager(t, q, time.Minute)
	ctx := context.Background()
	mt, err := m.StartCompanion(ctx, validStart())
	if err != nil {
		t.Fatal(err)
	}
	q.lines = []CompanionLine{{Seq: 1, Text: "an answer", At: "2026-12-06T12:00:00Z"}}
	q.tone = true
	want := CompanionSpeech{ID: 7, Text: "Hello there.", Audio: "UklGRiQAAABXQVZF", DurationMS: 1850}
	wantCancel := int64(6)
	q.speech, q.cancelSpeech = &want, &wantCancel

	r, err := m.CompanionReplies(ctx, mt.ID, "ana", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if r.Speech == nil || *r.Speech != want {
		t.Fatalf("speech = %+v, want %+v", r.Speech, want)
	}
	if r.CancelSpeech == nil || *r.CancelSpeech != wantCancel {
		t.Fatalf("cancel_speech = %v, want %d", r.CancelSpeech, wantCancel)
	}
	if len(r.Lines) != 1 || r.Lines[0].Seq != 1 || r.Lines[0].Text != "an answer" || r.NextSeq != 1 || !r.Tone || r.State != StateLive {
		t.Fatalf("existing fields changed: %+v", r)
	}

	// The window sees the same values, unchanged, in the JSON.
	body, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"lines", "next_seq", "tone", "state", "speech", "cancel_speech"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("%s missing from %s", key, body)
		}
	}
	var gotSpeech CompanionSpeech
	if err := json.Unmarshal(raw["speech"], &gotSpeech); err != nil || gotSpeech != want {
		t.Fatalf("speech JSON = %+v, %v; want %+v", gotSpeech, err, want)
	}
	var gotCancel int64
	if err := json.Unmarshal(raw["cancel_speech"], &gotCancel); err != nil || gotCancel != wantCancel {
		t.Fatalf("cancel_speech JSON = %d, %v; want %d", gotCancel, err, wantCancel)
	}

	// When Quorum sends neither, both are absent rather than null or zero.
	r, err = m.CompanionReplies(ctx, mt.ID, "ana", false, 1)
	if err != nil {
		t.Fatal(err)
	}
	if r.Speech != nil || r.CancelSpeech != nil {
		t.Fatalf("fields invented: %+v", r)
	}
	body, err = json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	raw = nil
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"speech", "cancel_speech"} {
		if _, ok := raw[key]; ok {
			t.Fatalf("%s should be absent from %s", key, body)
		}
	}
	for _, key := range []string{"lines", "next_seq", "tone", "state"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("%s missing from %s", key, body)
		}
	}
}

// TestCompanionSpeechReportRelay covers the spoken-clip report
// (hivecommons/hive#28571): the companion's outcome of the clip the replies
// poll handed it reaches Quorum's native meeting with the clip id, status
// and reason, with the same ownership and validation the other companion
// relays apply.
func TestCompanionSpeechReportRelay(t *testing.T) {
	q := newCompanionFake()
	m := newTestManager(t, q, time.Minute)
	ctx := context.Background()
	mt, err := m.StartCompanion(ctx, validStart())
	if err != nil {
		t.Fatal(err)
	}
	rep, err := m.CompanionSpeech(ctx, mt.ID, "ana", false, 7, CompanionSpeechPlayed, "")
	if err != nil || rep != (CompanionSpeechReport{ID: 7, Accepted: true}) {
		t.Fatalf("played = %+v, %v", rep, err)
	}
	rep, err = m.CompanionSpeech(ctx, mt.ID, "ana", false, 8, CompanionSpeechFailed, "barge_in")
	if err != nil || rep != (CompanionSpeechReport{ID: 8, Accepted: true}) {
		t.Fatalf("failed = %+v, %v", rep, err)
	}
	// A reason longer than Quorum keeps is truncated to what it would keep.
	long := strings.Repeat("x", CompanionSpeechReasonMaxChars+50)
	if _, err := m.CompanionSpeech(ctx, mt.ID, "ana", false, 9, CompanionSpeechFailed, long); err != nil {
		t.Fatal(err)
	}
	q.cmu.Lock()
	reports := append([]string(nil), q.speechReports...)
	q.cmu.Unlock()
	want := []string{"qc1/7/played/", "qc1/8/failed/barge_in", "qc1/9/failed/" + strings.Repeat("x", CompanionSpeechReasonMaxChars)}
	if len(reports) != len(want) {
		t.Fatalf("reports = %v", reports)
	}
	for i := range want {
		if reports[i] != want[i] {
			t.Fatalf("report %d = %q, want %q", i, reports[i], want[i])
		}
	}
	if _, err := m.CompanionSpeech(ctx, mt.ID, "bob", false, 7, CompanionSpeechPlayed, ""); !errors.Is(err, ErrCompanionNotYours) {
		t.Fatalf("other user = %v", err)
	}
	if _, err := m.CompanionSpeech(ctx, mt.ID, "owner", true, 7, CompanionSpeechPlayed, ""); err != nil {
		t.Fatalf("owner = %v", err)
	}
	for name, call := range map[string]func() error{
		"negative id": func() error {
			_, err := m.CompanionSpeech(ctx, mt.ID, "ana", false, -1, CompanionSpeechPlayed, "")
			return err
		},
		"bad status": func() error {
			_, err := m.CompanionSpeech(ctx, mt.ID, "ana", false, 7, "maybe", "")
			return err
		},
		"reason with played": func() error {
			_, err := m.CompanionSpeech(ctx, mt.ID, "ana", false, 7, CompanionSpeechPlayed, "why")
			return err
		},
	} {
		if err := call(); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	q.cmu.Lock()
	n := len(q.speechReports)
	q.cmu.Unlock()
	// The three reports above plus the owner's; the refusals never arrived.
	if n != len(want)+1 {
		t.Fatalf("refused reports reached Quorum: %v", q.speechReports)
	}
	q.speechErr = ErrNotLive
	if _, err := m.CompanionSpeech(ctx, mt.ID, "ana", false, 7, CompanionSpeechPlayed, ""); !errors.Is(err, ErrNotLive) {
		t.Fatalf("quorum not live = %v", err)
	}
	q.speechErr = nil
	if _, err := m.CompanionSpeech(ctx, "mtg-missing", "ana", false, 7, CompanionSpeechPlayed, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing = %v", err)
	}
	ended, err := m.EndCompanion(ctx, mt.ID, "ana", false)
	if err != nil || ended.State != StateEnded {
		t.Fatalf("end = %+v, %v", ended, err)
	}
	if _, err := m.CompanionSpeech(ctx, mt.ID, "ana", false, 7, CompanionSpeechPlayed, ""); !errors.Is(err, ErrNotLive) {
		t.Fatalf("report after end = %v", err)
	}
}

// TestCompanionTurnLogsFirstHintPerMeeting covers the hint's one record
// that survives a default hive (#29257): the first hint of a meeting is
// logged at Info — the default level, which drops the route's per-hint
// Debug record — once per meeting, naming the channel, seq and probability;
// later hints and refused hints add nothing.
func TestCompanionTurnLogsFirstHintPerMeeting(t *testing.T) {
	q := newCompanionFake()
	m := newTestManager(t, q, time.Minute)
	var buf bytes.Buffer
	m.log = slog.New(slog.NewTextHandler(&buf, nil))
	ctx := context.Background()
	mt, err := m.StartCompanion(ctx, validStart())
	if err != nil {
		t.Fatal(err)
	}
	if err := m.CompanionTurn(mt.ID, "ana", false, CompanionChannelCall, 3, 0.75); err != nil {
		t.Fatal(err)
	}
	if err := m.CompanionTurn(mt.ID, "ana", false, CompanionChannelMic, 4, 0.9); err != nil {
		t.Fatal(err)
	}
	logged := buf.String()
	if n := strings.Count(logged, "companion turn hint"); n != 1 {
		t.Fatalf("hint log lines = %d, want 1:\n%s", n, logged)
	}
	for _, want := range []string{"meeting=" + mt.ID, "channel=call", "seq=3", "probability=0.75"} {
		if !strings.Contains(logged, want) {
			t.Errorf("hint log missing %q:\n%s", want, logged)
		}
	}
	// A refused hint (someone else's meeting) logs nothing; the next
	// meeting's first hint logs its own line.
	if err := m.CompanionTurn(mt.ID, "bob", false, CompanionChannelMic, 5, 0.5); !errors.Is(err, ErrCompanionNotYours) {
		t.Fatalf("other user = %v", err)
	}
	mt2, err := m.StartCompanion(ctx, validStart())
	if err != nil {
		t.Fatal(err)
	}
	if err := m.CompanionTurn(mt2.ID, "ana", false, CompanionChannelMic, 1, 0.5); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(buf.String(), "companion turn hint"); n != 2 {
		t.Fatalf("hint log lines after a second meeting = %d, want 2:\n%s", n, buf.String())
	}
	if !strings.Contains(buf.String(), "meeting="+mt2.ID) {
		t.Errorf("second meeting's hint not logged:\n%s", buf.String())
	}
}

func TestCompanionRoutesRefuseOtherMeetings(t *testing.T) {
	q := newCompanionFake()
	q.joinRes = JoinResult{MeetingID: "q-meet", Platform: PlatformGoogleMeet, State: StateJoining}
	m := newTestManager(t, q, time.Minute)
	mt, err := m.Join(context.Background(), JoinRequest{URL: "https://meet.google.com/abc-defg-hij"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.CompanionReplies(context.Background(), mt.ID, "ana", true, 0); !errors.Is(err, ErrNotCompanion) {
		t.Fatalf("meet meeting = %v", err)
	}
	if _, err := m.Join(context.Background(), JoinRequest{Platform: PlatformCompanion}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("companion through Join = %v", err)
	}
}

func TestClientCompanionRoutes(t *testing.T) {
	var gotAuth, gotQuery, gotType, gotMethod string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotQuery, gotMethod = r.Header.Get("Authorization"), r.URL.RawQuery, r.Method
		gotType = r.Header.Get("Content-Type")
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("meeting_id") {
		case "gap":
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"error":"out of order","expected_seq":4}`)
		case "ended":
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"error":"not live","code":"not_live"}`)
		case "missing":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"no meeting"}`)
		case "bad":
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			_, _ = io.WriteString(w, `{"error":"too large"}`)
		case "boom":
			w.WriteHeader(http.StatusInternalServerError)
		case "garbled":
			_, _ = io.WriteString(w, `not json`)
		case "plain":
			_, _ = io.WriteString(w, `{"lines":[],"next_seq":0,"tone":false}`)
		default:
			if r.URL.Path == "/companion/outbox" {
				_, _ = io.WriteString(w, `{"lines":[{"seq":3,"text":"hi","at":"2026-11-16T12:00:00Z"}],"next_seq":3,"tone":true,"speech":{"id":4,"text":"Hi.","audio":"UklGRg==","duration_ms":900},"cancel_speech":3}`)
				return
			}
			if r.URL.Path == "/companion/speech" {
				_, _ = io.WriteString(w, `{"id":7,"accepted":false}`)
				return
			}
			_, _ = io.WriteString(w, `{"seq":2,"duplicate":true}`)
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "tok", nil)
	ctx := context.Background()

	res, err := c.CompanionAudio(ctx, "m1", CompanionChannelMic, 2, []byte{1, 2})
	if err != nil || res.Seq != 2 || !res.Duplicate {
		t.Fatalf("audio = %+v, %v", res, err)
	}
	if gotAuth != "Bearer tok" || gotQuery != "channel=mic&meeting_id=m1&seq=2" || string(gotBody) != "\x01\x02" {
		t.Fatalf("request: auth=%q query=%q body=%v", gotAuth, gotQuery, gotBody)
	}

	// The text-segment route (QUORUM_COMPANION_TEXT_SEGMENTS): same query
	// as audio, a JSON body, and quorum's answers mapped the same way.
	speechEnd := int64(1900)
	seg := CompanionTextSegment{StartMS: 1200, EndMS: 2100, SpeechEndMS: &speechEnd, Text: "hello Betty"}
	sres, err := c.CompanionSegment(ctx, "m1", CompanionChannelMic, 3, seg)
	if err != nil || sres.Seq != 2 || !sres.Duplicate {
		t.Fatalf("segment = %+v, %v", sres, err)
	}
	wantBody, _ := json.Marshal(seg)
	if gotAuth != "Bearer tok" || gotMethod != http.MethodPost || gotQuery != "channel=mic&meeting_id=m1&seq=3" ||
		gotType != "application/json" || string(gotBody) != string(wantBody) {
		t.Fatalf("segment request: auth=%q method=%q query=%q type=%q body=%s", gotAuth, gotMethod, gotQuery, gotType, gotBody)
	}
	var segGap *ChunkGapError
	if _, err := c.CompanionSegment(ctx, "gap", CompanionChannelCall, 9, seg); !errors.As(err, &segGap) || segGap.Expected != 4 {
		t.Fatalf("segment gap = %v", err)
	}
	// A Quorum with the feature off answers 404: the same not-found the
	// companion treats as "this hive takes no text segments".
	if _, err := c.CompanionSegment(ctx, "missing", CompanionChannelCall, 0, seg); !errors.Is(err, ErrNotFound) {
		t.Fatalf("segment feature off = %v", err)
	}
	if _, err := c.CompanionSegment(ctx, "garbled", CompanionChannelCall, 0, seg); err == nil {
		t.Fatal("garbled segment reply should fail")
	}

	// The speech-report route (hivecommons/hive#28571): the clip id, status
	// and reason travel as query parameters, and Quorum's answers map the
	// same way the segments route maps them.
	srep, err := c.CompanionSpeech(ctx, "m1", 7, CompanionSpeechFailed, "barge_in")
	if err != nil || srep.ID != 7 || srep.Accepted {
		t.Fatalf("speech = %+v, %v", srep, err)
	}
	if gotAuth != "Bearer tok" || gotMethod != http.MethodPost || gotQuery != "id=7&meeting_id=m1&reason=barge_in&status=failed" {
		t.Fatalf("speech request: auth=%q method=%q query=%q", gotAuth, gotMethod, gotQuery)
	}
	// A played report carries no reason; accepted false is a normal answer.
	if srep, err := c.CompanionSpeech(ctx, "m1", 7, CompanionSpeechPlayed, ""); err != nil || srep.Accepted {
		t.Fatalf("played = %+v, %v", srep, err)
	}
	if gotQuery != "id=7&meeting_id=m1&status=played" {
		t.Fatalf("played request query = %q", gotQuery)
	}
	if _, err := c.CompanionSpeech(ctx, "ended", 7, CompanionSpeechPlayed, ""); !errors.Is(err, ErrNotLive) {
		t.Fatalf("speech not live = %v", err)
	}
	if _, err := c.CompanionSpeech(ctx, "missing", 7, CompanionSpeechPlayed, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("speech missing = %v", err)
	}
	if _, err := c.CompanionSpeech(ctx, "garbled", 7, CompanionSpeechPlayed, ""); err == nil {
		t.Fatal("garbled speech reply should fail")
	}
	page, err := c.CompanionOutbox(ctx, "m1", -5)
	if err != nil || page.NextSeq != 3 || len(page.Lines) != 1 || page.Lines[0].Text != "hi" || !page.Tone || gotQuery != "after=0&meeting_id=m1" {
		t.Fatalf("outbox = %+v, %v (query %q)", page, err, gotQuery)
	}
	if page.Speech == nil || *page.Speech != (CompanionSpeech{ID: 4, Text: "Hi.", Audio: "UklGRg==", DurationMS: 900}) {
		t.Fatalf("outbox speech = %+v", page.Speech)
	}
	if page.CancelSpeech == nil || *page.CancelSpeech != 3 {
		t.Fatalf("outbox cancel_speech = %v", page.CancelSpeech)
	}
	if plain, err := c.CompanionOutbox(ctx, "plain", 0); err != nil || plain.Speech != nil || plain.CancelSpeech != nil {
		t.Fatalf("outbox without speech = %+v, %v", plain, err)
	}

	var gap *ChunkGapError
	if _, err := c.CompanionAudio(ctx, "gap", CompanionChannelCall, 9, nil); !errors.As(err, &gap) || gap.Expected != 4 || gap.Error() == "" {
		t.Fatalf("gap = %v", err)
	}
	if _, err := c.CompanionAudio(ctx, "ended", CompanionChannelCall, 0, nil); !errors.Is(err, ErrNotLive) {
		t.Fatalf("ended = %v", err)
	}
	if _, err := c.CompanionOutbox(ctx, "missing", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing = %v", err)
	}
	if _, err := c.CompanionAudio(ctx, "bad", CompanionChannelCall, 0, nil); !IsCode(err, CodeInvalidArgument) {
		t.Fatalf("too large = %v", err)
	}
	if _, err := c.CompanionAudio(ctx, "boom", CompanionChannelCall, 0, nil); err == nil {
		t.Fatal("500 should fail")
	}
	if _, err := c.CompanionAudio(ctx, "garbled", CompanionChannelCall, 0, nil); err == nil {
		t.Fatal("garbled audio reply should fail")
	}
	if _, err := c.CompanionOutbox(ctx, "garbled", 0); err == nil {
		t.Fatal("garbled outbox reply should fail")
	}
	srv.Close()
	if _, err := c.CompanionAudio(ctx, "m1", CompanionChannelCall, 0, nil); err == nil {
		t.Fatal("closed server should fail")
	}
}

func TestIsCompanionChannel(t *testing.T) {
	if !IsCompanionChannel("call") || !IsCompanionChannel("mic") || IsCompanionChannel("") {
		t.Fatal("channel check")
	}
}

func liveCompanion(t *testing.T, q *fakeCompanionQuorum, m *Manager, req CompanionStart) Meeting {
	t.Helper()
	mt, err := m.StartCompanion(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	q.stream("qc1") <- Event{Type: EventState, MeetingID: "qc1", State: StateLive}
	return waitConsent(t, m, mt.ID)
}

func TestCompanionWithoutSpeechOptInNeverSpeaks(t *testing.T) {
	q := newCompanionFake()
	m := newTestManager(t, q, time.Minute)
	mt := liveCompanion(t, q, m, validStart())
	if mt.VoiceEnabled || mt.Companion.SpeechAllowed {
		t.Fatalf("meeting = %+v, companion = %+v", mt, mt.Companion)
	}
	q.mu.Lock()
	join := q.joins[0]
	q.mu.Unlock()
	if join.SpeechAllowed {
		t.Fatalf("join args = %+v", join)
	}
	// Even with voice turned on by hand, say never reaches Quorum and
	// answers platform_unavailable, which the reply path sends to chat.
	if _, err := m.SetVoice(mt.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Say(context.Background(), mt.ID, "Hello."); !IsCode(err, CodePlatformUnavailable) {
		t.Fatalf("say err = %v", err)
	}
	q.mu.Lock()
	says := append([]string(nil), q.says...)
	q.mu.Unlock()
	if len(says) != 0 {
		t.Fatalf("says = %v", says)
	}
}

func TestCompanionSpeechOptInSaysTheDisclosureFirst(t *testing.T) {
	q := newCompanionFake()
	m := newTestManager(t, q, time.Minute)
	req := validStart()
	req.SpeechAllowed = true
	mt := liveCompanion(t, q, m, req)
	if !mt.VoiceEnabled || mt.VoiceCapable || !mt.Companion.SpeechAllowed {
		t.Fatalf("meeting = %+v, companion = %+v", mt, mt.Companion)
	}
	q.mu.Lock()
	join := q.joins[0]
	q.mu.Unlock()
	if !join.SpeechAllowed || join.Voice {
		t.Fatalf("join args = %+v", join)
	}
	ctx := context.Background()

	// A failed disclosure keeps the reply from being spoken.
	q.mu.Lock()
	q.sayErr = &ToolError{Tool: "say", Code: CodePlatformUnavailable, Message: "companion not connected"}
	q.mu.Unlock()
	if _, err := m.Say(ctx, mt.ID, "Hello."); !IsCode(err, CodePlatformUnavailable) {
		t.Fatalf("say err = %v", err)
	}
	if got, _ := m.Get(mt.ID); got.Companion.DisclosedAt != nil {
		t.Fatal("disclosure recorded although it was not spoken")
	}
	q.mu.Lock()
	q.sayErr, q.says = nil, nil
	q.mu.Unlock()

	for _, line := range []string{"Hello.", "Again."} {
		if _, err := m.Say(ctx, mt.ID, line); err != nil {
			t.Fatal(err)
		}
	}
	q.mu.Lock()
	says := append([]string(nil), q.says...)
	q.mu.Unlock()
	want := []string{SpeechText(CompanionDisclosureText), "Hello.", "Again."}
	if len(says) != len(want) {
		t.Fatalf("says = %q, want %q", says, want)
	}
	for i := range want {
		if says[i] != want[i] {
			t.Fatalf("says = %q, want %q", says, want)
		}
	}
	if got, _ := m.Get(mt.ID); got.Companion.DisclosedAt == nil {
		t.Fatal("disclosure not recorded on the meeting")
	}
	tr, err := m.Transcript(mt.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, ev := range tr {
		if ev.Reply != nil && ev.Reply.Trigger == ReplyTriggerDisclosure && ev.Reply.Kind == ReplyKindVoice && ev.Text == CompanionDisclosureText {
			found++
		}
	}
	if found != 1 {
		t.Fatalf("disclosure in transcript %d times: %+v", found, tr)
	}
}

func TestJoinArgsSpeechAllowedIsAdditive(t *testing.T) {
	off, _ := json.Marshal(JoinArgs{Platform: PlatformCompanion, DisplayName: "hive"})
	on, _ := json.Marshal(JoinArgs{Platform: PlatformCompanion, DisplayName: "hive", SpeechAllowed: true})
	if strings.Contains(string(off), "speech_allowed") || !strings.Contains(string(on), `"speech_allowed":true`) {
		t.Fatalf("off = %s, on = %s", off, on)
	}
}
