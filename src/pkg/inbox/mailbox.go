package inbox

import (
	"fmt"
	"time"
)

// Per-identity mailbox state (hivecommons/hive#24422), on top of the folder
// sidecar store: read/unread and flags per item, and the Archive and Trash
// mailboxes. It follows the folders.go rules: sidecar state keyed by
// (Source, ID), scoped to the dashboard user, never mutating upstream
// facts or connectors.
//
// Trash is a holding place, not a delete: moving an item there hides it
// from the Inbox and folders, restore brings it back, and only an explicit
// delete from Trash removes it for good (delete.go).

// Mailbox names for MailItemState.Mailbox; the empty string is the Inbox.
const (
	MailboxInbox   = ""
	MailboxArchive = "archive"
	MailboxTrash   = "trash"
)

// Mailbox errors.
var (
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

// ValidMailbox reports whether m names a known mailbox, so a handler can
// refuse a malformed write before it consults item visibility.
func ValidMailbox(m string) bool { return validMailbox(m) }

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
