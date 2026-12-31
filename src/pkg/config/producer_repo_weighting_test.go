package config

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/repoweight"
)

func TestProducerRepoWeightingDefaults(t *testing.T) {
	var c ProducerRepoWeightingConfig
	want := repoweight.Settings{FreeHours: 3, HeldHours: 8, HeldWeight: 0.05, MinInFlight: 10}
	if got := c.Settings(); got != want {
		t.Fatalf("defaults = %+v, want %+v (off)", got, want)
	}
	if c.Window() != 24*time.Hour || !c.FullListRole("sec-check") || c.FullListRole("quality") {
		t.Fatal("window or full-list default")
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	none, zero := []string{}, 0
	c = ProducerRepoWeightingConfig{Enabled: true, FullListRoles: &none, HeldWeightPercent: &zero}
	if c.FullListRole("sec-check") || c.Settings().HeldWeight != 0 || !c.Settings().Enabled {
		t.Fatal("an empty list and a weight of 0 are choices, not the default")
	}
}

func TestProducerRepoWeightingRefusesContradictions(t *testing.T) {
	over := 101
	for name, c := range map[string]ProducerRepoWeightingConfig{
		"negative":               {FreeHours: -1},
		"held below free":        {FreeHours: 9},
		"held equals free":       {FreeHours: 4, HeldHours: 4},
		"weight over 100":        {HeldWeightPercent: &over},
		"window over one week":   {WindowHours: 169},
		"in flight out of range": {MinInFlight: 10001},
	} {
		if c.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
