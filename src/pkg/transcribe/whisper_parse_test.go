package transcribe

import (
	"strings"
	"testing"
	"time"
)

// ParseWhisperJSON converts whisper-cli JSON: blank and non-speech segments
// are dropped, the rest carry their offset start, and the duration is the
// furthest segment end. A decode failure surfaces as an error.
func TestParseWhisperJSON(t *testing.T) {
	data := []byte(`{"result":{"language":"en"},"transcription":[` +
		`{"text":"  hello  ","offsets":{"from":0,"to":1200}},` +
		`{"text":"[BLANK_AUDIO]","offsets":{"from":1200,"to":1500}},` +
		`{"text":"   ","offsets":{"from":1500,"to":1600}},` +
		`{"text":" second ","offsets":{"from":1600,"to":2500}}]}`)
	got, err := ParseWhisperJSON(data, "base.en")
	if err != nil {
		t.Fatalf("ParseWhisperJSON: %v", err)
	}
	if got.Provider != WhisperName || got.Model != "base.en" || got.Language != "en" {
		t.Fatalf("result header = %+v, want whisper/base.en/en", got)
	}
	if len(got.Segments) != 2 {
		t.Fatalf("segments = %+v, want 2 (blank and non-speech dropped)", got.Segments)
	}
	if got.Segments[0].Text != "hello" || got.Segments[0].Start != 0 {
		t.Fatalf("first segment = %+v", got.Segments[0])
	}
	if got.Segments[1].Text != "second" || got.Segments[1].Start != 1600*time.Millisecond {
		t.Fatalf("second segment = %+v", got.Segments[1])
	}
	if got.Duration != 2500*time.Millisecond {
		t.Fatalf("duration = %v, want 2.5s (furthest segment end)", got.Duration)
	}
	if _, err := ParseWhisperJSON([]byte("not json"), "base.en"); err == nil || !strings.Contains(err.Error(), "decode transcript") {
		t.Fatalf("decode error = %v, want a decode transcript error", err)
	}
}
