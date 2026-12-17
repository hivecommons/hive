package inbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Renaming an Inbox item. The name a person gives an item is display state,
// kept hive-wide in the state store next to the routes (store.go), so the
// new name survives a reload and every viewer of this hive sees it. Every
// item of every source can be renamed, including one whose source produced
// no useful name at all: a Plaud recording the app never titled is listed as
// its timestamp, and that is exactly the item a person wants to name.
//
// The rename never touches Item.Title. The source's own title, file name or
// recording timestamp stays on the item, so provenance is kept: the Inbox
// shows it as secondary text on a renamed item and keeps the item's
// deep link, routes and Knowledge fact on the same (source, id) key.

// MaxItemNameRunes bounds a custom item name, matching the bound on a hive
// recording's title (RecordingTitleRunes). A longer name is refused rather
// than truncated, so a long paste does not silently lose its tail.
const MaxItemNameRunes = 200

var (
	// ErrItemNameRequired refuses a name that is empty after trimming.
	ErrItemNameRequired = errors.New("a name is required")
	// ErrItemNameTooLong refuses a name over MaxItemNameRunes.
	ErrItemNameTooLong = fmt.Errorf("a name may be at most %d characters", MaxItemNameRunes)
	// ErrItemNameInvalid refuses a name carrying control characters (a line
	// break or a tab), which would break the one-line display and a tooltip.
	ErrItemNameInvalid = errors.New("a name may not contain control characters")
)

// CleanItemName trims a proposed name and validates it. The returned name is
// what gets stored; the error is one of ErrItemNameRequired,
// ErrItemNameTooLong or ErrItemNameInvalid.
func CleanItemName(name string) (string, error) {
	clean := strings.TrimSpace(name)
	if clean == "" {
		return "", ErrItemNameRequired
	}
	if utf8.RuneCountInString(clean) > MaxItemNameRunes {
		return "", ErrItemNameTooLong
	}
	for _, r := range clean {
		if unicode.IsControl(r) {
			return "", ErrItemNameInvalid
		}
	}
	return clean, nil
}

// Rename stores name as the display name of key and records who renamed it
// and when. The caller validates the name (CleanItemName) first. An item
// carrying a delete tombstone is refused: writing its name entry would
// recreate the entry without the tombstone and bring the item back.
func (s *Store) Rename(key, name, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	if e := s.entries[key]; e != nil && e.DeletedAt != nil {
		return ErrItemNotFound
	}
	now := s.now()
	e := s.entry(key)
	e.Name = name
	e.RenamedBy = by
	e.RenamedAt = &now
	return s.save()
}

// Name returns the persisted display name of key, if any.
func (s *Store) Name(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	e := s.entries[key]
	if e == nil || e.Name == "" {
		return "", false
	}
	return e.Name, true
}

// ClearName drops an item's display name, so it is listed under the source's
// own title again. It reports whether a name was set.
func (s *Store) ClearName(key string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	e := s.entries[key]
	if e == nil || e.Name == "" {
		return false, nil
	}
	e.Name, e.RenamedBy, e.RenamedAt = "", "", nil
	return true, s.save()
}

// Renamed is what a rename recorded.
type Renamed struct {
	Source string `json:"source"`
	ItemID string `json:"item_id"`
	// DisplayName is the stored name.
	DisplayName string `json:"display_name"`
	// Title is the source's own title, kept for provenance.
	Title     string    `json:"title"`
	RenamedBy string    `json:"renamed_by,omitempty"`
	RenamedAt time.Time `json:"renamed_at,omitzero"`
}

// Rename gives one item the name actor chose. It is open to every item of
// every kind, whatever its state, because a name changes nothing about the
// item itself: its file, audio, transcript, routes and shares stay as they
// were. The name is validated with CleanItemName and refused for an item the
// Inbox does not list (ErrItemNotFound).
func (s *Service) Rename(ctx context.Context, source, id, name, actor string) (Renamed, error) {
	it, found, _ := s.Find(ctx, source, id)
	if !found {
		return Renamed{}, ErrItemNotFound
	}
	clean, err := CleanItemName(name)
	if err != nil {
		return Renamed{}, err
	}
	if err := s.Store.Rename(it.Key(), clean, actor); err != nil {
		return Renamed{}, err
	}
	return Renamed{Source: source, ItemID: id, DisplayName: clean, Title: it.Title, RenamedBy: actor, RenamedAt: s.now()}, nil
}

// ResetName puts one item back under its source's own title. It reports
// whether a custom name was set (false when there was nothing to reset).
func (s *Service) ResetName(ctx context.Context, source, id string) (bool, error) {
	if _, found, _ := s.Find(ctx, source, id); !found {
		return false, ErrItemNotFound
	}
	return s.Store.ClearName(Key(source, id))
}
