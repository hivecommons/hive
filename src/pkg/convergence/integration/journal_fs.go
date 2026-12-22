package integration

import (
	"os"
	"path/filepath"
)

// journalFS is every filesystem call the journal's write, replay, takeover
// rewrite and compaction paths make that can change or fail to read the
// journal. They go through this one table so a test can fail each of them in
// turn and show that no acknowledged record is lost and that a replay still
// succeeds.
var journalFS = defaultJournalFS()

type journalFileOps struct {
	openFile func(name string, flag int, perm os.FileMode) (*os.File, error)
	open     func(name string) (*os.File, error)
	rename   func(oldpath, newpath string) error
	link     func(oldname, newname string) error
	remove   func(name string) error
	write    func(f *os.File, b []byte) (int, error)
	sync     func(f *os.File) error
	truncate func(f *os.File, size int64) error
	glob     func(pattern string) ([]string, error)
}

func defaultJournalFS() journalFileOps {
	return journalFileOps{
		openFile: os.OpenFile,
		open:     os.Open,
		rename:   os.Rename,
		link:     os.Link,
		remove:   os.Remove,
		write:    func(f *os.File, b []byte) (int, error) { return f.Write(b) },
		sync:     func(f *os.File) error { return f.Sync() },
		truncate: func(f *os.File, size int64) error { return f.Truncate(size) },
		glob:     filepath.Glob,
	}
}
