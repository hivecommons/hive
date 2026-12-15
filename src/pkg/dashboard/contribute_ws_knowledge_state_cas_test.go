package dashboard

import (
	"sync"
	"testing"
)

// hivecommons/hive#24150: knowledge-state saves raced other profile writers in
// a load-then-CAS loop and gave up with a version conflict after two tries.
// They now update under the save lock, so concurrent writers never fail them.
func TestSaveContributorKnowledgeState_NoConflictUnderConcurrentWrites(t *testing.T) {
	t.Setenv("HIVE_CONTRIBUTORS_DIR", t.TempDir())
	if err := saveContributorProfile(&ContributorProfile{GitHubUsername: "busy"}); err != nil {
		t.Fatalf("seed profile: %v", err)
	}

	const rounds = 50
	var wg sync.WaitGroup
	errs := make(chan error, 2*rounds)
	for i := 0; i < rounds; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			if _, err := saveContributorKnowledgeState("busy", i%2 == 0, ""); err != nil {
				errs <- err
			}
		}(i)
		go func() {
			defer wg.Done()
			// Another writer bumping the version, as a stats update would.
			_, _ = updateContributorProfile("busy", func(p *ContributorProfile) bool {
				p.TasksCompleted++
				return true
			})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("knowledge state save failed under contention: %v", err)
	}

	p, err := loadContributorProfile("busy")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if p.TasksCompleted != rounds {
		t.Fatalf("concurrent writer lost updates: TasksCompleted=%d want %d", p.TasksCompleted, rounds)
	}
}

func TestSaveContributorKnowledgeState_UnchangedSkipsWrite(t *testing.T) {
	t.Setenv("HIVE_CONTRIBUTORS_DIR", t.TempDir())
	if err := saveContributorProfile(&ContributorProfile{GitHubUsername: "steady"}); err != nil {
		t.Fatalf("seed profile: %v", err)
	}
	first, err := saveContributorKnowledgeState("steady", true, "")
	if err != nil || first == nil || first.KnowledgeLoaded == nil || !*first.KnowledgeLoaded {
		t.Fatalf("first save: profile=%+v err=%v", first, err)
	}
	second, err := saveContributorKnowledgeState("steady", true, "")
	if err != nil {
		t.Fatalf("second save: %v", err)
	}
	if second.Version != first.Version {
		t.Fatalf("unchanged knowledge state rewrote the profile: version %d -> %d", first.Version, second.Version)
	}
	third, err := saveContributorKnowledgeState("steady", false, "index missing")
	if err != nil {
		t.Fatalf("third save: %v", err)
	}
	if third.Version != first.Version+1 || *third.KnowledgeLoaded || third.KnowledgeError != "index missing" {
		t.Fatalf("changed knowledge state not persisted: %+v", third)
	}
}
