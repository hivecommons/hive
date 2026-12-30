package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeCompanionService is the meetings fake plus the companion side.
type fakeCompanionService struct {
	fakeMeetingsService
	cmu       sync.Mutex
	cerr      error
	starts    []CompanionStartRequest
	startUser string
	audio     []string
	segments  []string
	speech    []string
	owner     bool
	after     int64
	turns     []string
}

func (f *fakeCompanionService) CompanionInfo() any {
	return map[string]any{"consent_version": "companion-test", "sample_rate": 16000}
}

func (f *fakeCompanionService) StartCompanion(_ context.Context, req CompanionStartRequest, user string) (any, error) {
	f.cmu.Lock()
	defer f.cmu.Unlock()
	f.starts, f.startUser = append(f.starts, req), user
	if f.cerr != nil {
		return nil, f.cerr
	}
	return map[string]any{"id": "mtg-c1", "platform": "companion", "state": "live"}, nil
}

func (f *fakeCompanionService) CompanionAudio(_ context.Context, id, user string, asOwner bool, channel string, seq int, pcm []byte) (any, error) {
	f.cmu.Lock()
	defer f.cmu.Unlock()
	f.audio = append(f.audio, id+"/"+user+"/"+channel+"/"+string(rune('0'+seq))+"/"+string(pcm))
	f.owner = asOwner
	if f.cerr != nil {
		return nil, f.cerr
	}
	return map[string]any{"seq": seq, "duplicate": false}, nil
}

func (f *fakeCompanionService) CompanionSegment(_ context.Context, id, user string, asOwner bool, channel string, seq int, seg CompanionSegmentRequest) (any, error) {
	f.cmu.Lock()
	defer f.cmu.Unlock()
	if f.cerr != nil {
		return nil, f.cerr
	}
	f.segments = append(f.segments, fmt.Sprintf("%s/%s/%v/%s/%d/%d-%d/%s", id, user, asOwner, channel, seq, seg.StartMS, seg.EndMS, seg.Text))
	return map[string]any{"seq": seq, "duplicate": false}, nil
}

func (f *fakeCompanionService) CompanionReplies(_ context.Context, _, _ string, _ bool, after int64) (any, error) {
	f.cmu.Lock()
	defer f.cmu.Unlock()
	f.after = after
	if f.cerr != nil {
		return nil, f.cerr
	}
	return map[string]any{"lines": []any{}, "next_seq": after, "state": "live"}, nil
}

func (f *fakeCompanionService) CompanionSpeech(_ context.Context, id, user string, asOwner bool, clipID int64, status, reason string) (any, error) {
	f.cmu.Lock()
	defer f.cmu.Unlock()
	if f.cerr != nil {
		return nil, f.cerr
	}
	f.speech = append(f.speech, fmt.Sprintf("%s/%s/%v/%d/%s/%s", id, user, asOwner, clipID, status, reason))
	return map[string]any{"id": clipID, "accepted": true}, nil
}

func (f *fakeCompanionService) EndCompanion(_ context.Context, id, _ string, _ bool) (any, error) {
	if f.cerr != nil {
		return nil, f.cerr
	}
	return map[string]any{"id": id, "state": "ended"}, nil
}

func (f *fakeCompanionService) CompanionTurn(_ context.Context, id, user string, asOwner bool, channel string, seq int, probability float64) error {
	f.cmu.Lock()
	defer f.cmu.Unlock()
	if f.cerr != nil {
		return f.cerr
	}
	f.turns = append(f.turns, fmt.Sprintf("%s/%s/%v/%s/%d/%g", id, user, asOwner, channel, seq, probability))
	return nil
}

func companionRequest(s *Server, method, path, body, role string, verified bool) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Hive-User", "ana")
	if role != "" {
		req.Header.Set("X-Hive-Role", role)
	}
	if verified {
		req.Header.Set(ownerRoleVerifiedHeader, "true")
	}
	s.mux.ServeHTTP(rec, req)
	return rec
}

func TestCompanionRoutesNeedOwnerOrReadWriteAndTheFeature(t *testing.T) {
	s, _ := apiServer(t)
	if rec := companionRequest(s, http.MethodGet, "/api/companion/info", "", "read-write", false); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no meetings = %d", rec.Code)
	}
	s.SetMeetingsService(&fakeMeetingsService{})
	if rec := companionRequest(s, http.MethodGet, "/api/companion/info", "", "read-write", false); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("meetings without companion = %d", rec.Code)
	}
	s.SetMeetingsService(&fakeCompanionService{})
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/companion/info"},
		{http.MethodPost, "/api/companion/meetings"},
		{http.MethodPost, "/api/companion/meetings/mtg-c1/audio?channel=mic&seq=0"},
		{http.MethodPost, "/api/companion/meetings/mtg-c1/segments?channel=mic&seq=0"},
		{http.MethodGet, "/api/companion/meetings/mtg-c1/replies"},
		{http.MethodPost, "/api/companion/meetings/mtg-c1/speech?id=1&status=played"},
		{http.MethodPost, "/api/companion/meetings/mtg-c1/end"},
		{http.MethodPost, "/api/companion/meetings/mtg-c1/turn?channel=mic&seq=0&probability=0.5"},
	} {
		if rec := companionRequest(s, tc.method, tc.path, "{}", "read", false); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s as read = %d", tc.method, tc.path, rec.Code)
		}
		if rec := companionRequest(s, tc.method, tc.path, "{}", "owner", false); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s as unverified owner = %d", tc.method, tc.path, rec.Code)
		}
	}
	if rec := companionRequest(s, http.MethodGet, "/api/companion/info", "", "read-write", false); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "companion-test") {
		t.Fatalf("info = %d %s", rec.Code, rec.Body.String())
	}
}

func TestCompanionStartAudioRepliesEnd(t *testing.T) {
	s, _ := apiServer(t)
	f := &fakeCompanionService{}
	s.SetMeetingsService(f)

	rec := companionRequest(s, http.MethodPost, "/api/companion/meetings",
		`{"title":"Standup <b>x</b>","app":"zoom","host_name":"Ana","consent_version":"v1","consent_attested":true}`, "read-write", false)
	if rec.Code != http.StatusCreated {
		t.Fatalf("start = %d %s", rec.Code, rec.Body.String())
	}
	if len(f.starts) != 1 || f.starts[0].Title != "Standup x" || !f.starts[0].ConsentAttested || f.startUser != "ana" {
		t.Fatalf("start request = %+v by %q", f.starts, f.startUser)
	}
	if rec := companionRequest(s, http.MethodPost, "/api/companion/meetings", "not json", "read-write", false); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad body = %d", rec.Code)
	}

	if rec := companionRequest(s, http.MethodPost, "/api/companion/meetings/mtg-c1/audio?channel=mic&seq=3", "pcm", "owner", true); rec.Code != http.StatusOK {
		t.Fatalf("audio = %d %s", rec.Code, rec.Body.String())
	}
	if f.audio[0] != "mtg-c1/ana/mic/3/pcm" || !f.owner {
		t.Fatalf("audio call = %v owner=%v", f.audio, f.owner)
	}
	for _, q := range []string{"channel=mic", "channel=mic&seq=-1", "channel=mic&seq=x"} {
		if rec := companionRequest(s, http.MethodPost, "/api/companion/meetings/mtg-c1/audio?"+q, "", "read-write", false); rec.Code != http.StatusBadRequest {
			t.Errorf("audio %q = %d", q, rec.Code)
		}
	}
	big := strings.Repeat("a", companionMaxChunkBytes+1)
	if rec := companionRequest(s, http.MethodPost, "/api/companion/meetings/mtg-c1/audio?channel=mic&seq=0", big, "read-write", false); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("big chunk = %d", rec.Code)
	}

	// A text segment reaches the service with its channel, seq and body.
	if rec := companionRequest(s, http.MethodPost, "/api/companion/meetings/mtg-c1/segments?channel=mic&seq=2",
		`{"start_ms":1200,"end_ms":2100,"speech_end_ms":1900,"text":"hello Betty"}`, "owner", true); rec.Code != http.StatusOK {
		t.Fatalf("segment = %d %s", rec.Code, rec.Body.String())
	}
	if len(f.segments) != 1 || f.segments[0] != "mtg-c1/ana/true/mic/2/1200-2100/hello Betty" {
		t.Fatalf("segment call = %v", f.segments)
	}
	if rec := companionRequest(s, http.MethodPost, "/api/companion/meetings/mtg-c1/segments?channel=mic&seq=2", "not json", "read-write", false); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad segment body = %d", rec.Code)
	}
	for _, q := range []string{"channel=mic", "channel=mic&seq=-1", "channel=mic&seq=x"} {
		if rec := companionRequest(s, http.MethodPost, "/api/companion/meetings/mtg-c1/segments?"+q, "{}", "read-write", false); rec.Code != http.StatusBadRequest {
			t.Errorf("segment %q = %d", q, rec.Code)
		}
	}
	if len(f.segments) != 1 {
		t.Fatalf("bad segments reached the service: %v", f.segments)
	}

	if rec := companionRequest(s, http.MethodGet, "/api/companion/meetings/mtg-c1/replies?after=7", "", "read-write", false); rec.Code != http.StatusOK || f.after != 7 {
		t.Fatalf("replies = %d after=%d", rec.Code, f.after)
	}
	if rec := companionRequest(s, http.MethodGet, "/api/companion/meetings/mtg-c1/replies?after=-2", "", "read-write", false); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad after = %d", rec.Code)
	}
	if rec := companionRequest(s, http.MethodPost, "/api/companion/meetings/mtg-c1/end", "", "read-write", false); rec.Code != http.StatusOK {
		t.Fatalf("end = %d", rec.Code)
	}
}

// TestCompanionSpeechReport covers the spoken-clip report route
// (hivecommons/hive#28571): the companion's outcome of the clip the replies
// poll handed it, ?id=N&status=played|failed[&reason=R], reaches the
// service with the meeting, user and report, and a malformed report is
// refused before it does.
func TestCompanionSpeechReport(t *testing.T) {
	s, _ := apiServer(t)
	f := &fakeCompanionService{}
	s.SetMeetingsService(f)

	if rec := companionRequest(s, http.MethodPost, "/api/companion/meetings/mtg-c1/speech?id=7&status=played", "", "read-write", false); rec.Code != http.StatusOK {
		t.Fatalf("played = %d %s", rec.Code, rec.Body.String())
	}
	if rec := companionRequest(s, http.MethodPost, "/api/companion/meetings/mtg-c1/speech?id=8&status=failed&reason=barge_in", "", "owner", true); rec.Code != http.StatusOK {
		t.Fatalf("failed = %d %s", rec.Code, rec.Body.String())
	}
	want := []string{"mtg-c1/ana/false/7/played/", "mtg-c1/ana/true/8/failed/barge_in"}
	if len(f.speech) != len(want) {
		t.Fatalf("speech calls = %v", f.speech)
	}
	for i := range want {
		if f.speech[i] != want[i] {
			t.Fatalf("speech call %d = %q, want %q", i, f.speech[i], want[i])
		}
	}

	for _, q := range []string{
		"id=7",
		"id=x&status=played",
		"id=-1&status=played",
		"id=7&status=maybe",
		"id=7&status=played&reason=why",
	} {
		if rec := companionRequest(s, http.MethodPost, "/api/companion/meetings/mtg-c1/speech?"+q, "", "read-write", false); rec.Code != http.StatusBadRequest {
			t.Errorf("speech %q = %d", q, rec.Code)
		}
	}
	if len(f.speech) != len(want) {
		t.Fatalf("malformed reports reached the service: %v", f.speech)
	}

	f.cerr = ErrMeetingNotFound
	if rec := companionRequest(s, http.MethodPost, "/api/companion/meetings/nope/speech?id=7&status=played", "", "read-write", false); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown meeting = %d", rec.Code)
	}
	f.cerr = ErrMeetingForbidden
	if rec := companionRequest(s, http.MethodPost, "/api/companion/meetings/mtg-c1/speech?id=7&status=played", "", "read-write", false); rec.Code != http.StatusForbidden {
		t.Fatalf("someone else's meeting = %d", rec.Code)
	}
}

func TestCompanionErrorsMapToStatuses(t *testing.T) {
	s, _ := apiServer(t)
	f := &fakeCompanionService{}
	s.SetMeetingsService(f)
	for _, tc := range []struct {
		err  error
		code int
	}{
		{&CompanionGapError{Expected: 4}, http.StatusConflict},
		{ErrMeetingForbidden, http.StatusForbidden},
		{ErrMeetingUnavailable, http.StatusServiceUnavailable},
		{ErrMeetingNotFound, http.StatusNotFound},
		{ErrMeetingInvalid, http.StatusBadRequest},
		{ErrMeetingConflict, http.StatusConflict},
		{errors.New("quorum down"), http.StatusBadGateway},
	} {
		f.cerr = tc.err
		for _, call := range []struct{ method, path string }{
			{http.MethodPost, "/api/companion/meetings"},
			{http.MethodPost, "/api/companion/meetings/mtg-c1/audio?channel=call&seq=1"},
			{http.MethodPost, "/api/companion/meetings/mtg-c1/segments?channel=call&seq=1"},
			{http.MethodGet, "/api/companion/meetings/mtg-c1/replies"},
			{http.MethodPost, "/api/companion/meetings/mtg-c1/speech?id=1&status=played"},
			{http.MethodPost, "/api/companion/meetings/mtg-c1/end"},
		} {
			body := "{}"
			rec := companionRequest(s, call.method, call.path, body, "read-write", false)
			if rec.Code != tc.code {
				t.Errorf("%v on %s = %d, want %d", tc.err, call.path, rec.Code, tc.code)
			}
		}
	}
	f.cerr = &CompanionGapError{Expected: 4}
	rec := companionRequest(s, http.MethodPost, "/api/companion/meetings/mtg-c1/audio?channel=call&seq=9", "", "read-write", false)
	var body struct {
		ExpectedSeq int `json:"expected_seq"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.ExpectedSeq != 4 {
		t.Fatalf("gap body = %s (%v)", rec.Body.String(), err)
	}
	rec = companionRequest(s, http.MethodPost, "/api/companion/meetings/mtg-c1/segments?channel=call&seq=9", "{}", "read-write", false)
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.ExpectedSeq != 4 {
		t.Fatalf("segment gap body = %s (%v)", rec.Body.String(), err)
	}
}

func TestCompanionTurnSignal(t *testing.T) {
	s, _ := apiServer(t)
	f := &fakeCompanionService{}
	s.SetMeetingsService(f)

	rec := companionRequest(s, http.MethodPost, "/api/companion/meetings/mtg-c1/turn?channel=call&seq=4&probability=0.83", "", "read-write", false)
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("turn = %d %s", rec.Code, rec.Body.String())
	}
	if len(f.turns) != 1 || f.turns[0] != "mtg-c1/ana/false/call/4/0.83" {
		t.Fatalf("turn call = %v", f.turns)
	}
	for _, q := range []string{"probability=0&seq=0&channel=mic", "probability=1&seq=0&channel=call"} {
		if rec := companionRequest(s, http.MethodPost, "/api/companion/meetings/mtg-c1/turn?"+q, "", "owner", true); rec.Code != http.StatusNoContent {
			t.Errorf("turn %q = %d", q, rec.Code)
		}
	}

	for _, q := range []string{
		"seq=0&probability=0.5",
		"channel=speaker&seq=0&probability=0.5",
		"channel=mic&probability=0.5",
		"channel=mic&seq=-1&probability=0.5",
		"channel=mic&seq=0",
		"channel=mic&seq=0&probability=x",
		"channel=mic&seq=0&probability=-0.1",
		"channel=mic&seq=0&probability=1.5",
		"channel=mic&seq=0&probability=NaN",
	} {
		if rec := companionRequest(s, http.MethodPost, "/api/companion/meetings/mtg-c1/turn?"+q, "", "read-write", false); rec.Code != http.StatusBadRequest {
			t.Errorf("turn %q = %d", q, rec.Code)
		}
	}
	if len(f.turns) != 3 {
		t.Fatalf("bad hints reached the service: %v", f.turns)
	}

	f.cerr = ErrMeetingNotFound
	if rec := companionRequest(s, http.MethodPost, "/api/companion/meetings/nope/turn?channel=mic&seq=0&probability=0.5", "", "read-write", false); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown meeting = %d", rec.Code)
	}
	f.cerr = ErrMeetingForbidden
	if rec := companionRequest(s, http.MethodPost, "/api/companion/meetings/mtg-c1/turn?channel=mic&seq=0&probability=0.5", "", "read-write", false); rec.Code != http.StatusForbidden {
		t.Fatalf("someone else's meeting = %d", rec.Code)
	}
}
