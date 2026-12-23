package mergestack

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// FileStore keeps each ledger as one JSON file in Dir, which must be on the
// hive's durable volume: a restart then continues the stacks it finds, and
// their refs are deleted when they are merged or discarded instead of being
// orphaned. A write replaces the file whole. A file that cannot be decoded
// reads as an empty ledger: its proofs are lost and rebuilt, never guessed.
//
// Writers are serialized by the caller (the automerge lanes hold the
// destination merge lease of the base while they advance its stack); the lock
// here only orders the goroutines of one process.
type FileStore struct {
	Dir string
	mu  sync.Mutex
}

type fileRecord struct {
	Key   string `json:"key"`
	Stack Stack  `json:"stack"`
}

const (
	ledgerDirMode  = 0o755
	ledgerFileMode = 0o644
	ledgerSuffix   = ".json"
)

func (f *FileStore) path(key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(f.Dir, hex.EncodeToString(sum[:])+ledgerSuffix)
}

func (f *FileStore) Load(key string) (Stack, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, err := os.ReadFile(f.path(key))
	if errors.Is(err, fs.ErrNotExist) {
		return Stack{}, nil
	}
	if err != nil {
		return Stack{}, err
	}
	var rec fileRecord
	if json.Unmarshal(data, &rec) != nil || rec.Key != key {
		return Stack{}, nil
	}
	return rec.Stack, nil
}

func (f *FileStore) Save(key string, st Stack) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, err := json.Marshal(fileRecord{Key: key, Stack: st})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(f.Dir, ledgerDirMode); err != nil {
		return err
	}
	next := f.path(key) + ".next"
	file, err := os.OpenFile(next, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, ledgerFileMode)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(next, f.path(key))
}

// Keys lists the ledgers whose key starts with prefix.
func (f *FileStore) Keys(prefix string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entries, err := os.ReadDir(f.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ledgerSuffix) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(f.Dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		var rec struct {
			Key string `json:"key"`
		}
		if json.Unmarshal(data, &rec) == nil && strings.HasPrefix(rec.Key, prefix) {
			keys = append(keys, rec.Key)
		}
	}
	return keys, nil
}
