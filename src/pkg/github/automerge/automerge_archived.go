package automerge

// archivedWriteTransport is the transport's process-lifetime memo of the
// repositories GitHub refused a write on because they are archived and
// read-only (hgithub.Client.ArchivedWrite, hivecommons/hive#14026). The
// engine shares it so its own writes stop retrying the same 403 every sweep
// (hivecommons/hive#21203).
type archivedWriteTransport interface {
	ArchivedWrite(repo string, err error) bool
}

// archivedWrite reports whether repo is known to be archived: with a nil err
// it consults the memo; with a write error it records the repo when err is
// GitHub's archived-repository refusal and reports whether it was one.
func (c *Engine) archivedWrite(repo string, err error) bool {
	t, ok := c.transport.(archivedWriteTransport)
	return ok && t.ArchivedWrite(repo, err)
}
