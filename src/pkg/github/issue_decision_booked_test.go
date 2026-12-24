package github

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A row enumerated before the decision was posted cannot erase the direction
// booked with it; a row read after it can.
func TestWithStandingDirectionKeepsABookedDecisionFromAnOlderRow(t *testing.T) {
	booked := time.Date(2026, 12, 23, 23, 27, 43, 0, time.UTC)
	store := stagelabels.NewStore("", nil)
	key := stagelabels.Key("org/repo", 7)
	store.NoteDirection(key, booked, false)

	older := IssueStageInput{Repo: "org/repo", Number: 7, DirectionRead: true, UpdatedAt: booked.Add(-time.Hour)}
	if in := withStandingDirection(older, store, key, nil); !in.StandingDirection {
		t.Fatal("a row older than the decision erased it")
	}
	newer := older
	newer.UpdatedAt = booked.Add(time.Hour)
	if in := withStandingDirection(newer, store, key, nil); in.StandingDirection {
		t.Fatal("a row read after the direction was withdrawn must clear it")
	}
}
