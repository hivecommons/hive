package inbox

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Per-identity mailbox state (hivecommons/hive#24422), on top of the folder
// sidecar store: read/unread and flags per item, the Archive and Trash
// mailboxes, and the composer's drafts. It follows the folders.go rules:
// sidecar state keyed by (Source, ID) (drafts by their own id), scoped to
// the dashboard user, never mutating upstream facts or connectors.
//
// Trash is a holding place, not a delete: moving an item there hides it
// from the Inbox and folders, restore brings it back, and only an explicit
// delete from Trash removes it for good (delete.go). Drafts are kept until
// their author deletes them; sending one needs an outbound mail transport
// this tree does not have (see the send API's honest refusal).

// Mailbox names for MailItemState.Mailbox; the empty string is the Inbox.
const (
	MailboxInbox   = ""
	MailboxArchive = "archive"
	MailboxTrash   = "trash"
)

// Draft and mailbox bounds.
const (
	// MaxDraftsPerUser bounds how many drafts one identity keeps.
	MaxDraftsPerUser = 100
	// MaxDraftFieldRunes bounds each of a draft's text fields.
	MaxDraftFieldRunes = 500
	// MaxDraftBodyRunes bounds a draft's body.
	MaxDraftBodyRunes = 20000
	// draftIDPrefix starts every draft id.
	draftIDPrefix = "drf-"
)

// Mailbox errors.
var (
	// ErrDraftNotFound is returned for a draft the identity does not have.
	ErrDraftNotFound = errors.New("no such draft")
	// ErrMailboxUnknown refuses an item-state write naming a mailbox that
	// does not exist.
	ErrMailboxUnknown = fmt.Errorf("mailbox must be one of %q, %q or empty", MailboxArchive, MailboxTrash)
)

// MailItemState is one item's per-identity mailbox state.
type MailItemState struct {
	// Read is the viewer's read mark. An item no state exists for inherits
	// Read from Processed (a triaged item reads as read).
	Read    bool `json:"read"`
	Flagged bool `json:"flagged,omitempty"`
	// Mailbox is "", archive or trash. Folder membership is separate
	// (folders.go): a folder view lists mailbox "" items only.
	Mailbox   string    `json:"mailbox,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Draft is one saved composer draft.
type Draft struct {
	ID string `json:"id"`
	// To is the recipient line as typed (there is no transport yet, so it
	// is never resolved or validated against anything).
	To string `json:"to,omitempty"`
	// Subject is the draft's subject line.
	Subject string `json:"subject,omitempty"`
	// Body is the composed text, quoted original included.
	Body string `json:"body,omitempty"`
	// InReplyTo is the "source/id" key of the item this draft answers, when
	// Reply, Reply All or Forward opened it.
	InReplyTo string    `json:"in_reply_to,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// mailboxItemState returns (creating when needed) one item's state.
func (s *FolderStore) mailboxItemState(user, key string) *MailItemState {
	st := s.user(user)
	if st.States == nil {
		st.States = map[string]*MailItemState{}
	}
	if st.States[key] == nil {
		st.States[key] = &MailItemState{}
	}
	return st.States[key]
}

// validMailbox reports whether m is a known mailbox.
func validMailbox(m string) bool {
	return m == MailboxInbox || m == MailboxArchive || m == MailboxTrash
}

// SetRead marks items read (or unread) for the identity.
func (s *FolderStore) SetRead(user string, keys []string, read bool) error {
	return s.mutateItemStates(user, keys, func(st *MailItemState) { st.Read = read })
}

// SetFlagged flags (or unflags) items for the identity.
func (s *FolderStore) SetFlagged(user string, keys []string, flagged bool) error {
	return s.mutateItemStates(user, keys, func(st *MailItemState) { st.Flagged = flagged })
}

// SetMailbox moves items into a mailbox ("" restores them to the Inbox).
func (s *FolderStore) SetMailbox(user string, keys []string, mailbox string) error {
	if !validMailbox(mailbox) {
		return ErrMailboxUnknown
	}
	return s.mutateItemStates(user, keys, func(st *MailItemState) { st.Mailbox = mailbox })
}

func (s *FolderStore) mutateItemStates(user string, keys []string, fn func(*MailItemState)) error {
	if len(keys) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	for _, key := range keys {
		st := s.mailboxItemState(user, key)
		fn(st)
		st.UpdatedAt = s.now()
	}
	return s.save()
}

// ApplyMailState layers the identity's mailbox state onto a listed item
// set: Read (defaulting to the item's triaged state), Flagged and Mailbox.
func (s *FolderStore) ApplyMailState(items []Item, user string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	st := s.state(user)
	for i := range items {
		items[i].Read = items[i].Processed
		if st == nil {
			continue
		}
		if m := st.States[items[i].Key()]; m != nil {
			items[i].Read = m.Read
			items[i].Flagged = m.Flagged
			items[i].Mailbox = m.Mailbox
		}
	}
}

// cleanDraft bounds a draft's fields.
func cleanDraft(d Draft) Draft {
	d.To = truncateRunes(strings.TrimSpace(d.To), MaxDraftFieldRunes)
	d.Subject = truncateRunes(strings.TrimSpace(d.Subject), MaxDraftFieldRunes)
	d.Body = truncateRunes(strings.TrimSpace(d.Body), MaxDraftBodyRunes)
	d.InReplyTo = strings.TrimSpace(d.InReplyTo)
	return d
}

// SaveDraft creates or updates one draft of the identity; an empty id is
// assigned one, and the newest MaxDraftsPerUser drafts are kept.
func (s *FolderStore) SaveDraft(user string, d Draft) (Draft, error) {
	d = cleanDraft(d)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	st := s.user(user)
	if st.Drafts == nil {
		st.Drafts = map[string]*Draft{}
	}
	if d.ID == "" {
		d.ID = fmt.Sprintf("%s%d", draftIDPrefix, s.now().UnixNano())
	} else if !strings.HasPrefix(d.ID, draftIDPrefix) {
		return Draft{}, ErrDraftNotFound
	}
	d.UpdatedAt = s.now()
	c := d
	st.Drafts[d.ID] = &c
	if len(st.Drafts) > MaxDraftsPerUser {
		oldest := ""
		var oldestAt time.Time
		for id, dr := range st.Drafts {
			if oldest == "" || dr.UpdatedAt.Before(oldestAt) {
				oldest, oldestAt = id, dr.UpdatedAt
			}
		}
		if oldest != "" && oldest != d.ID {
			delete(st.Drafts, oldest)
		}
	}
	return d, s.save()
}

// Draft returns one draft of the identity.
func (s *FolderStore) Draft(user, id string) (Draft, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	st := s.state(user)
	if st == nil {
		return Draft{}, false
	}
	d, ok := st.Drafts[id]
	if !ok {
		return Draft{}, false
	}
	return *d, true
}

// Drafts lists the identity's drafts, newest first.
func (s *FolderStore) Drafts(user string) []Draft {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	var out []Draft
	if st := s.state(user); st != nil {
		for _, d := range st.Drafts {
			out = append(out, *d)
		}
	}
	sortDraftsNewest(out)
	return out
}

// DeleteDraft removes one draft of the identity.
func (s *FolderStore) DeleteDraft(user, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	st := s.state(user)
	if st == nil || st.Drafts[id] == nil {
		return ErrDraftNotFound
	}
	delete(st.Drafts, id)
	return s.save()
}

func sortDraftsNewest(out []Draft) {
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
}
