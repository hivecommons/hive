package workflowmodel

import (
	"encoding/json"
	"testing"
)

// The agent cadences a workflow declares (hivecommons/hive#28663):
// spec.cadences compiles, refuses what it cannot read, and a workflow that
// declares none keeps the hive's governor.modes settings.

func TestCompileCadencesValid(t *testing.T) {
	cs := CadenceSpec{Modes: map[string]map[string]CadenceValue{
		"idle": {
			"scanner":  {Interval: "15m"},
			"guide":    {Interval: "pause"},
			"quality":  {Times: []string{"09:30", "14:00"}, Days: []string{"mon", "wed"}, TZ: "UTC"},
			"reviewer": {Cron: "0 6 * * *", TZ: "America/New_York"},
			"outreach": {Interval: "continuous"},
		},
		"busy": {"scanner": {Interval: "5m"}},
	}}
	out, errs := CompileCadences(cs)
	if len(errs) != 0 {
		t.Fatalf("errs %v", errs)
	}
	if len(out) != 2 || len(out["idle"]) != 5 {
		t.Fatalf("%+v", out)
	}
}

func TestCompileCadencesInvalid(t *testing.T) {
	for name, cs := range map[string]*CadenceSpec{
		"unknown mode":      {Modes: map[string]map[string]CadenceValue{"frenzy": {"scanner": {Interval: "5m"}}}},
		"empty mode":        {Modes: map[string]map[string]CadenceValue{"idle": {}}},
		"empty agent":       {Modes: map[string]map[string]CadenceValue{"idle": {"": {Interval: "5m"}}}},
		"bad interval":      {Modes: map[string]map[string]CadenceValue{"idle": {"scanner": {Interval: "soon"}}}},
		"negative":          {Modes: map[string]map[string]CadenceValue{"idle": {"scanner": {Interval: "-5m"}}}},
		"two forms":         {Modes: map[string]map[string]CadenceValue{"idle": {"scanner": {Interval: "5m", Cron: "0 6 * * *", TZ: "UTC"}}}},
		"no form":           {Modes: map[string]map[string]CadenceValue{"idle": {"scanner": {TZ: "UTC"}}}},
		"times no tz":       {Modes: map[string]map[string]CadenceValue{"idle": {"scanner": {Times: []string{"09:00"}}}}},
		"bad tz":            {Modes: map[string]map[string]CadenceValue{"idle": {"scanner": {Cron: "0 6 * * *", TZ: "Mars/Olympus"}}}},
		"bad time of day":   {Modes: map[string]map[string]CadenceValue{"idle": {"scanner": {Times: []string{"9h00"}, TZ: "UTC"}}}},
		"bad day":           {Modes: map[string]map[string]CadenceValue{"idle": {"scanner": {Times: []string{"09:00"}, Days: []string{"funday"}, TZ: "UTC"}}}},
		"bad cron":          {Modes: map[string]map[string]CadenceValue{"idle": {"scanner": {Cron: "not a cron", TZ: "UTC"}}}},
		"object continuous": {Modes: map[string]map[string]CadenceValue{"idle": {"scanner": {Interval: "continuous", TZ: "UTC"}}}},
	} {
		if _, errs := CompileCadences(cs); len(errs) == 0 {
			t.Fatalf("%s compiled", name)
		}
	}
}

func TestCadenceValueUnmarshal(t *testing.T) {
	var spec Spec
	doc := `{"cadences": {"modes": {"idle": {"scanner": "15m", "guide": {"times": ["09:00"], "tz": "UTC"}}}}}`
	if err := json.Unmarshal([]byte(doc), &spec); err != nil {
		t.Fatal(err)
	}
	cs := spec.Cadences
	if cs == nil || len(cs.Modes) != 1 {
		t.Fatalf("%+v", cs)
	}
	scanner := cs.Modes["idle"]["scanner"]
	if scanner.Interval != "15m" || scanner.IsObject() {
		t.Fatalf("string form %+v", scanner)
	}
	guide := cs.Modes["idle"]["guide"]
	if len(guide.Times) != 1 || guide.Times[0] != "09:00" || guide.TZ != "UTC" || !guide.IsObject() {
		t.Fatalf("object form %+v", guide)
	}
}

func TestCompileCadencesDiagnostics(t *testing.T) {
	m := techdocs(t)
	m.Spec.Cadences = CadenceSpec{Modes: map[string]map[string]CadenceValue{"frenzy": {"scanner": {Interval: "5m"}}}}
	_, diags, err := Compile(m)
	if err == nil {
		t.Fatal("must refuse")
	}
	var codes []string
	for _, d := range diags {
		codes = append(codes, d.Code)
	}
	if !contains(codes, CodeBadCadence) {
		t.Fatalf("diagnostics %v", codes)
	}
}

// A model that declares no cadences keeps its hash, so hive-default's
// golden file does not change.
func TestCadencesSpecKeepsExistingHash(t *testing.T) {
	before := techdocs(t).Hash()
	again := techdocs(t)
	again.Spec.Cadences = CadenceSpec{}
	if again.Hash() != before {
		t.Fatal("an empty cadences section must not change the hash")
	}
	again.Spec.Cadences = CadenceSpec{Modes: map[string]map[string]CadenceValue{"idle": {"scanner": {Interval: "15m"}}}}
	if again.Hash() == before {
		t.Fatal("a declared cadence must change the hash")
	}
}

func TestProfileCadenceFor(t *testing.T) {
	m := techdocs(t)
	m.Spec.Cadences = CadenceSpec{Modes: map[string]map[string]CadenceValue{
		"busy": {"scanner": {Interval: "5m"}, "replica-1": {Interval: "7m"}},
		"idle": {"scanner": {Interval: "1h"}, "writer": {Interval: "2h"}},
	}}
	p, _, err := Compile(m)
	if err != nil {
		t.Fatal(err)
	}
	// The mode's own entry.
	if v, ok := p.CadenceFor("busy", "scanner", ""); !ok || v.Interval != "5m" {
		t.Fatalf("busy scanner %+v %v", v, ok)
	}
	// A replica falls back to its base agent in the same mode.
	if v, ok := p.CadenceFor("busy", "replica-2", "scanner"); !ok || v.Interval != "5m" {
		t.Fatalf("busy replica %+v %v", v, ok)
	}
	// A mode with no entry falls back to idle.
	if v, ok := p.CadenceFor("quiet", "scanner", ""); !ok || v.Interval != "1h" {
		t.Fatalf("quiet scanner %+v %v", v, ok)
	}
	// No declaration anywhere: the hive's setting applies.
	if _, ok := p.CadenceFor("quiet", "reviewer", ""); ok {
		t.Fatal("reviewer must not resolve")
	}
	// No mode names the idle mode twice.
	if v, ok := p.CadenceFor("idle", "scanner", ""); !ok || v.Interval != "1h" {
		t.Fatalf("idle scanner %+v %v", v, ok)
	}
}
