package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/rebasemerge"
)

func TestRecordLaneRebaseDeliveryStartsClock(t *testing.T) {
	store := useRebaseAttemptsStore(t)
	t0 := time.Date(2026, 12, 22, 5, 3, 0, 0, time.UTC)
	store.Observe("o/r", 7, "sha1", t0)
	store.Dispatch("o/r", 7, "scanner", t0)

	recordLaneRebaseDelivery("o/r", 7, t0.Add(time.Minute))
	a, _ := store.Get("o/r", 7)
	if !a.Delivered() {
		t.Fatalf("claim did not record delivery: %+v", a)
	}
	if _, adv := store.Expire("o/r", 7, 15*time.Minute, t0.Add(20*time.Minute)); !adv {
		t.Fatalf("attempt should expire 15m after delivery, not wait the backstop")
	}
}

func TestRecordLaneRebaseDeliveryIgnoresUndispatched(t *testing.T) {
	store := useRebaseAttemptsStore(t)
	recordLaneRebaseDelivery("o/r", 9, time.Now()) // no episode: no panic
	store.Observe("o/r", 9, "sha1", time.Now())
	recordLaneRebaseDelivery("o/r", 9, time.Now())
	if a, _ := store.Get("o/r", 9); a.Delivered() {
		t.Fatalf("undispatched attempt marked delivered")
	}
	_ = rebasemerge.MaxRebaseAttempts
}
