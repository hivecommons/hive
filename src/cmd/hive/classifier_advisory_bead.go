package main

import (
	"regexp"
	"strconv"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// Metadata keys on a classifier advisory bead. The key is the dedupe identity;
// the others make a closed bead identifiable and usable as knowledge.
const (
	classifierKeyMetaKey         = "classifier_key"
	classifierOccurrencesMetaKey = "occurrences"
	classifierFirstSeenMetaKey   = "first_seen"
	classifierLastSeenMetaKey    = "last_seen"
	classifierDetailMetaKey      = "detail"
)

// threadRefPattern matches a thread ("owner/repo#N") usable as a bead ExternalRef.
var threadRefPattern = regexp.MustCompile(`^[\w.-]+/[\w.-]+#\d+$`)

// fileClassifierAdvisory records a classifier finding on store. A repeat of an
// open advisory with the same key bumps its occurrence count and last_seen
// instead of filing a new bead; once that bead is closed, a recurrence opens a
// fresh one.
func fileClassifierAdvisory(store *beads.Store, a scheduler.ClassifierAdvisory, now time.Time) error {
	stamp := now.UTC().Format(time.RFC3339)
	var openID string
	store.ReadEach(beads.ListFilter{}, func(b *beads.Bead) {
		if openID != "" || b.Type != beads.TypeAdvisory || b.Status == beads.StatusClosed || b.Status == beads.StatusDone {
			return
		}
		if b.Meta(classifierKeyMetaKey) == a.Key {
			openID = b.ID
		}
	})
	if openID != "" {
		err := store.Update(openID, func(b *beads.Bead) {
			n, _ := strconv.Atoi(b.Meta(classifierOccurrencesMetaKey))
			if n < 1 {
				n = 1
			}
			setMeta(b, classifierOccurrencesMetaKey, strconv.Itoa(n+1))
			setMeta(b, classifierLastSeenMetaKey, stamp)
			setMeta(b, classifierDetailMetaKey, a.Detail)
		})
		if err != nil {
			return err
		}
		return store.SetLastSeenAt(openID, now)
	}
	ref := ""
	if threadRefPattern.MatchString(a.Source) {
		ref = a.Source
	}
	created, err := store.Create(a.Title, beads.TypeAdvisory, beads.PriorityHigh, a.Agent, ref)
	if err != nil {
		return err
	}
	_ = store.MarkHiveFiled(created.ID)
	err = store.Update(created.ID, func(b *beads.Bead) {
		b.Notes = "The ioscan semantic classifier acted on untrusted text. " + a.Detail
		setMeta(b, ioscanClassifierBeadKey, a.Detail)
		setMeta(b, classifierDetailMetaKey, a.Detail)
		setMeta(b, classifierKeyMetaKey, a.Key)
		setMeta(b, classifierOccurrencesMetaKey, "1")
		setMeta(b, classifierFirstSeenMetaKey, stamp)
		setMeta(b, classifierLastSeenMetaKey, stamp)
		setMeta(b, "rule", a.Rule)
		setMeta(b, "action", a.Action)
		setMeta(b, "text_sha256", a.TextHash)
		if a.Source != "" {
			setMeta(b, "source", a.Source)
		}
	})
	if err != nil {
		return err
	}
	return store.SetLastSeenAt(created.ID, now)
}

func setMeta(b *beads.Bead, key, value string) {
	if b.Metadata == nil {
		b.Metadata = make(map[string]interface{})
	}
	b.Metadata[key] = value
}
