package config

import (
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestMeetingsImproveDefaultsApply(t *testing.T) {
	var p MeetingsPersonaImprove
	if err := p.Validate(); err != nil {
		t.Fatalf("zero improve config: %v", err)
	}
	got := p.Resolve().IntValues()
	for _, b := range MeetingsImproveIntBounds() {
		if got[b.Key] != b.Default {
			t.Errorf("%s = %d, want default %d", b.Key, got[b.Key], b.Default)
		}
		if b.Default < b.Min || b.Default > b.Max {
			t.Errorf("%s default %d outside [%d, %d]", b.Key, b.Default, b.Min, b.Max)
		}
	}
	r := p.Resolve()
	if r.Interval != 24*time.Hour || r.Window != 14*24*time.Hour || r.SlowMS != DefaultMeetingsImproveSlowMS || r.Repo != "" {
		t.Fatalf("resolved %+v", r)
	}
}

func TestMeetingsImproveBounds(t *testing.T) {
	for _, b := range MeetingsImproveIntBounds() {
		for _, v := range []int{b.Min, b.Max} {
			p := MeetingsPersonaImprove{}
			setImproveInt(t, &p, b.Key, v)
			if err := p.Validate(); err != nil {
				t.Errorf("%s=%d rejected: %v", b.Key, v, err)
			}
			if got := p.Resolve().IntValues()[b.Key]; got != v {
				t.Errorf("%s resolved %d, want %d", b.Key, got, v)
			}
		}
		for _, v := range []int{-1, b.Min - 1, b.Max + 1} {
			if v == 0 {
				continue
			}
			p := MeetingsPersonaImprove{}
			setImproveInt(t, &p, b.Key, v)
			err := p.Validate()
			if err == nil || !strings.Contains(err.Error(), "meetings.persona.improve."+b.Key) {
				t.Errorf("%s=%d: err %v, want an out-of-bounds error", b.Key, v, err)
			}
		}
	}
	if err := (MeetingsPersonaImprove{Repo: "not-a-repo"}).Validate(); err == nil {
		t.Error("repo without owner accepted")
	}
	if err := (MeetingsPersonaImprove{Repo: "/owner/repo/"}).Validate(); err != nil {
		t.Errorf("trimmed repo rejected: %v", err)
	}
}

func TestMeetingsImproveEnvBounds(t *testing.T) {
	t.Setenv(MeetingsPersonaImproveSlowMSEnv, "999999")
	if err := (MeetingsPersonaImprove{}).Validate(); err == nil || !strings.Contains(err.Error(), "slow_ms") {
		t.Fatalf("out-of-bounds env slow_ms: %v", err)
	}
	t.Setenv(MeetingsPersonaImproveSlowMSEnv, "9000")
	p := MeetingsPersonaImprove{SlowMS: 8000}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := p.Resolve().SlowMS; got != 9000 {
		t.Fatalf("env slow_ms %d, want 9000 over config", got)
	}
	if o := (MeetingsPersonaConfig{Improve: p}).Overrides(); o["improve.slow_ms"] != MeetingsPersonaSourceEnv {
		t.Fatalf("overrides %v", o)
	}
}

func TestMeetingsImproveOverridesAndYAML(t *testing.T) {
	p := MeetingsPersonaConfig{Improve: MeetingsPersonaImprove{
		IntervalHours: 6, WindowDays: 7, BackoffDays: 30, MaxPerPass: 1, MaxPerDay: 4, MinEvidence: 3, SlowMS: 5000, Repo: "o/r",
	}}
	o := p.Overrides()
	for _, k := range []string{"improve.interval_hours", "improve.window_days", "improve.backoff_days", "improve.max_per_pass",
		"improve.max_per_day", "improve.min_evidence", "improve.slow_ms", "improve.repo"} {
		if o[k] != MeetingsPersonaSourceConfig {
			t.Errorf("%s = %q, want config", k, o[k])
		}
	}
	data, err := yaml.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var back MeetingsPersonaConfig
	if err := yaml.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if back.Improve != p.Improve {
		t.Fatalf("yaml round trip %+v, want %+v\n%s", back.Improve, p.Improve, data)
	}
}

func setImproveInt(t *testing.T, p *MeetingsPersonaImprove, key string, v int) {
	t.Helper()
	switch key {
	case "interval_hours":
		p.IntervalHours = v
	case "window_days":
		p.WindowDays = v
	case "backoff_days":
		p.BackoffDays = v
	case "max_per_pass":
		p.MaxPerPass = v
	case "max_per_day":
		p.MaxPerDay = v
	case "min_evidence":
		p.MinEvidence = v
	case "slow_ms":
		p.SlowMS = v
	default:
		t.Fatalf("unknown improve key %q", key)
	}
}
