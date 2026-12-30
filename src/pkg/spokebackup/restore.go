package spokebackup

import (
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/hivecommons/hive/pkg/hubbackup"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// Restoring a spoke archive back into a data directory (#6529).
//
// Decrypting an archive was already possible — `hive-backup extract` calls
// hubbackup.Extract, which is format-agnostic and accepts a spoke archive
// unchanged. What was missing was the step AFTER extraction: nothing mapped the
// archive's two prefixes onto the container's /data layout, and nothing checked
// that the destination was not already a DIFFERENT hive. Doing it by hand meant
// a `cp` per path plus remembering that beads/ nests one level deeper, with no
// guard at all against splicing one hive's identity, config and GitHub App keys
// onto another's.
//
// The mapping is a flat rename of the two archive prefixes:
//
//	spoke/<name>         -> <dataDir>/<name>
//	beads/<agent>/<rel>  -> <dataDir>/beads/<agent>/<rel>
//	nous/<rel>           -> <dataDir>/nous/<rel>        (#11694)
//	bead-synth-wiki/<slug>.md -> <dataDir>/vaults/bead-synth-wiki/<slug>.md
//	MANIFEST.json        -> not restored; it is archive metadata, not spoke state
//
// Everything else in the archive is ignored and reported, so a hub
// disaster-recovery archive pointed at this path fails loudly rather than
// half-restoring.
//
// Ownership is deliberately NOT set here. The entrypoint re-applies it on every
// boot — 0600 on the runtime config (hive_harden_runtime_config) and a per-agent
// chown of beads/<agent> — so a restore that guessed at container-internal UIDs
// would be both redundant and wrong when run from a host shell.

// restoreSecretMode is the mode forced onto every restored credential and
// config file: owner-only, no group or other access.
//
// hubbackup.Extract already masks group/other WRITE off an archive-supplied
// mode, but not group/other READ — so an archive claiming 0644 on a
// gh-app-key*.pem would restore a world-readable GitHub App private key. These
// files have exactly one correct mode and the archive does not get a say in it.
// The entrypoint hardens the config files again at boot; this closes the window
// before that first boot, and covers restores that never boot a container at
// all (a host-side migration staging directory, for example).
const restoreSecretMode fs.FileMode = 0o600

// restoreDirMode is the mode for directories this restore creates. Matches the
// 0755 hubbackup.Extract uses for extracted parents; beads dirs are re-chowned
// per agent by the entrypoint at boot.
const restoreDirMode fs.FileMode = 0o755

// restoreStagingPrefix names the temporary directory a restore extracts into
// before moving files to their final paths. It is created INSIDE the target
// data dir so every move is a same-filesystem rename (atomic, no partial file
// ever visible at a real path) and so the decrypted GitHub App keys never touch
// a world-traversable /tmp on the way through.
const restoreStagingPrefix = ".hive-restore-"

// RestoreOptions configures Restore.
type RestoreOptions struct {
	// DataDir is the target spoke data directory — the container's /data.
	// Required; Restore never falls back to the ambient DataDir(), because a
	// destructive default is a bad default.
	DataDir string

	// Force permits a restore whose identity check failed: the destination
	// already holds a hive-id that differs from the archive's, or the archive
	// carries no hive-id to compare against a destination that does. Without
	// it, both cases refuse.
	Force bool

	// DryRun reports what WOULD be written without writing anything. The
	// archive is still decrypted and verified, and the identity and
	// destination checks still run. The stale-staging sweep is skipped too,
	// so a dry run leaves the destination untouched.
	DryRun bool
}

// RestoreResult reports what a restore did, or (on a dry run) would do. It
// carries paths and counts only — never file content, and never the key.
type RestoreResult struct {
	// ArchiveHiveID is the hive-id carried by the archive, empty when it has
	// none (a backup taken before the hive registered).
	ArchiveHiveID string

	// ExistingHiveID is the hive-id already present at the destination, empty
	// when the destination is fresh.
	ExistingHiveID string

	// Forced is true when the identity check failed and Force overrode it, so
	// a caller can log the override rather than let it pass silently.
	Forced bool

	// Files lists the restored paths, relative to DataDir, sorted.
	Files []string

	// BeadDirs lists the per-agent bead directories restored, sorted.
	BeadDirs []string

	// NousFiles counts the files restored under <dataDir>/nous (#11694).
	NousFiles int

	// Ignored lists archive members outside the spoke layout that were NOT
	// restored, sorted. MANIFEST.json is expected here; anything else means
	// the archive holds more than this restore path understands.
	Ignored []string

	// Manifest is the archive's verified manifest.
	Manifest *hubbackup.Manifest

	// DryRun echoes the option, so a caller rendering Files cannot mistake a
	// plan for an outcome.
	DryRun bool
}

// Restore decrypts a spoke backup archive and writes it into opts.DataDir.
//
// key must come from hubbackup.LoadKey / ResolveKey. It is the key that SEALED
// the archive, which for a cross-deployment restore is the source hive's
// escrowed key — the destination's own key setting is irrelevant to opening a
// foreign archive.
//
// Nothing reaches a real destination path until the archive has been verified
// (SHA-256 manifest) AND the identity check has passed: the archive is decrypted
// into a staging directory first, and that staging directory is removed on every
// path out. A refused restore writes no config and no GitHub App key, but it is
// not quite byte-for-byte: stale .hive-restore-* staging directories stranded by
// an earlier, interrupted restore are swept before the identity check runs (see
// sweepStaleStaging), so even a refusal removes them and the decrypted GitHub
// App keys they hold. A dry run skips the sweep and writes nothing at all.
func Restore(key, sealed []byte, opts RestoreOptions, logger *slog.Logger) (*RestoreResult, error) {
	if len(key) == 0 {
		return nil, fmt.Errorf("no backup key supplied: a spoke archive cannot be opened without the key that sealed it")
	}
	dataDir := strings.TrimSpace(opts.DataDir)
	if dataDir == "" {
		return nil, fmt.Errorf("no destination data directory supplied")
	}
	if logger == nil {
		logger = slog.Default()
	}

	// Create the destination up front. A fresh restore onto a brand-new volume
	// is the primary case, so a missing directory is normal, not an error.
	if err := os.MkdirAll(dataDir, restoreDirMode); err != nil {
		return nil, fmt.Errorf("prepare destination %s: %w", dataDir, err)
	}

	// Hold an exclusive lock on the destination for the whole restore (dry run
	// included: its staging directory must not be swept either). A second
	// restore into the same directory refuses here instead of sweeping, or
	// colliding with, the first one's live staging directory (#28575).
	unlock, err := lockRestoreDir(dataDir)
	if err != nil {
		return nil, err
	}
	defer unlock()

	// The sweep writes to the destination, so a dry run — whose contract is
	// to write nothing — skips it; the next real restore sweeps instead.
	if !opts.DryRun {
		sweepStaleStaging(dataDir, logger)
	}

	staging, err := os.MkdirTemp(dataDir, restoreStagingPrefix)
	if err != nil {
		return nil, fmt.Errorf("create staging directory under %s: %w", dataDir, err)
	}
	// The staging tree holds decrypted GitHub App private keys. Remove it on
	// every path out, including the refusal paths below.
	defer func() {
		if rmErr := os.RemoveAll(staging); rmErr != nil {
			logger.Warn("spoke restore: could not remove staging directory",
				"dir", staging, "err", rmErr)
		}
	}()

	// Exclusive creation catches aliased archive paths before the plan walks
	// staging, where an overwritten member would no longer be visible.
	man, err := hubbackup.ExtractNewFiles(key, sealed, staging)
	if err != nil {
		return nil, fmt.Errorf("open archive: %w", err)
	}

	plan, err := planRestore(staging, dataDir)
	if err != nil {
		return nil, err
	}
	if len(plan.moves) == 0 {
		return nil, fmt.Errorf(
			"archive contains no %q entries, so it does not look like a spoke backup — "+
				"a hub disaster-recovery archive is restored with `hive-backup extract` "+
				"plus manual Secret/PVC reassembly, not this command", spokePrefix)
	}

	res := &RestoreResult{
		ArchiveHiveID: plan.archiveHiveID,
		Ignored:       plan.ignored,
		Manifest:      man,
		DryRun:        opts.DryRun,
		Files:         plan.relPaths(),
		BeadDirs:      plan.beadDirs(),
		NousFiles:     plan.nousFiles,
	}

	existing, err := readHiveID(filepath.Join(dataDir, hiveIDFile))
	if err != nil {
		return nil, fmt.Errorf("read destination %s: %w", hiveIDFile, err)
	}
	res.ExistingHiveID = existing

	if mismatch := identityRefusal(plan.archiveHiveID, existing); mismatch != "" {
		if !opts.Force {
			return nil, fmt.Errorf("%s — pass -force to restore anyway", mismatch)
		}
		res.Forced = true
		logger.Warn("spoke restore: identity check overridden by -force",
			"reason", mismatch, "archive_hive_id", plan.archiveHiveID, "existing_hive_id", existing)
	}

	if err := plan.checkDestinations(dataDir, staging); err != nil {
		return nil, err
	}

	if opts.DryRun {
		return res, nil
	}

	for _, mv := range plan.moves {
		if err := os.MkdirAll(filepath.Dir(mv.dst), restoreDirMode); err != nil {
			return nil, fmt.Errorf("create %s: %w", filepath.Dir(mv.dst), err)
		}
		if mv.secret {
			if err := os.Chmod(mv.src, restoreSecretMode); err != nil {
				return nil, fmt.Errorf("harden %s: %w", mv.rel, err)
			}
		}
		// Same filesystem by construction (staging lives inside dataDir), so
		// this is an atomic replace: a reader never sees a half-written
		// hive-id or a truncated App key.
		if err := os.Rename(mv.src, mv.dst); err != nil {
			return nil, fmt.Errorf("restore %s: %w", mv.rel, err)
		}
	}

	logger.Info("spoke restore complete",
		"data_dir", dataDir,
		"files", len(res.Files),
		"bead_dirs", len(res.BeadDirs),
		"nous_files", res.NousFiles,
		"hive_id", res.ArchiveHiveID,
		"forced", res.Forced)
	return res, nil
}

// restoreMove is one staged file and where it belongs under the data dir.
type restoreMove struct {
	// rel is the destination path relative to the data dir, used in messages
	// and in the result so neither leaks the staging directory's random name.
	rel string
	src string
	dst string
	// secret marks a file whose mode is forced to restoreSecretMode rather
	// than trusted from the archive.
	secret bool
}

// restorePlan is the full set of moves derived from a staged archive, plus what
// the plan noticed about the archive along the way.
type restorePlan struct {
	moves         []restoreMove
	ignored       []string
	archiveHiveID string
	beads         map[string]struct{}
	nousFiles     int
}

type restorePath struct {
	path string
	rel  string // Empty for a directory needed by a planned file.
	info os.FileInfo

	parent     string
	parentInfo os.FileInfo
	suffix     string
}

// checkDestinations detects conflicts across the whole plan before any file is moved.
func (p *restorePlan) checkDestinations(dataDir, staging string) error {
	root, err := filepath.Abs(dataDir)
	if err != nil {
		return fmt.Errorf("resolve destination %s: %w", dataDir, err)
	}
	// A restored file must also preserve the links used to reach dataDir.
	directories := make(map[string]os.FileInfo)
	root, err = checkRestoreDirectory("", root, directories)
	if err != nil {
		return fmt.Errorf("resolve destination %s: %w", dataDir, err)
	}

	destinations := make([]string, 0, len(p.moves))
	for _, mv := range p.moves {
		parent, err := checkRestoreDirectory(root, filepath.Dir(mv.rel), directories)
		if err != nil {
			return err
		}
		destinations = append(destinations, filepath.Join(parent, filepath.Base(mv.rel)))
	}
	aliases := make(map[string][]restorePath)
	for dir, entry := range directories {
		if entry == nil || entry.Mode()&os.ModeSymlink != 0 {
			key := restoreNameKey(dir)
			aliases[key] = append(aliases[key], restorePath{path: dir, info: entry})
		}
	}
	probeRoot := filepath.Join(root, filepath.Base(staging))
	for i, dst := range destinations {
		rel := p.moves[i].rel
		if _, usedAsDirectory := directories[dst]; usedAsDirectory {
			return fmt.Errorf("cannot create directory %s: archive also restores a file there", rel)
		}
		// Rename replaces a destination symlink itself.
		info, err := os.Lstat(dst)
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("check restore destination %s: %w", rel, err)
		}
		if info != nil && info.IsDir() {
			return fmt.Errorf("cannot restore %s: destination is a directory", rel)
		}
		path := restorePath{path: dst, rel: rel, info: info}
		key := restoreNameKey(dst)
		alias, err := findRestorePathAlias(&path, aliases[key], root, probeRoot)
		if err != nil {
			return err
		}
		if alias != nil {
			if alias.rel == "" {
				return fmt.Errorf("cannot create directory %s: archive also restores a file there", rel)
			}
			return fmt.Errorf("cannot restore %s and %s: both resolve to the same destination file", alias.rel, rel)
		}
		aliases[key] = append(aliases[key], path)
	}
	return nil
}

// checkRestoreDirectory records each entry a planned parent needs as a directory,
// including intermediate symlinks that would disappear from an EvalSymlinks result.
func checkRestoreDirectory(parent, path string, directories map[string]os.FileInfo) (string, error) {
	volume := filepath.VolumeName(path)
	if path == volume && filepath.IsAbs(path) {
		return path, nil
	}
	path = path[len(volume):]
	if len(path) > 0 && os.IsPathSeparator(path[0]) {
		if volume == "" {
			volume = filepath.VolumeName(parent)
		}
		parent = volume + string(filepath.Separator)
	}
	parts := strings.FieldsFunc(path, func(r rune) bool {
		return r == '/' || r == filepath.Separator
	})
	for _, part := range parts {
		switch part {
		case ".":
			continue
		case "..":
			parent = filepath.Dir(parent)
			continue
		}

		parent = filepath.Join(parent, part)
		directories[parent] = nil
		info, err := os.Lstat(parent)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("check parent directory %s: %w", parent, err)
		}
		directories[parent] = info
		if info.IsDir() {
			continue
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return "", fmt.Errorf("cannot create directory %s: path is not a directory", parent)
		}
		// Stat rejects dangling links and cycles before we follow the link.
		if _, err := os.Stat(parent); err != nil {
			return "", fmt.Errorf("check parent directory %s: %w", parent, err)
		}
		target, err := os.Readlink(parent)
		if err != nil {
			return "", fmt.Errorf("read parent directory link %s: %w", parent, err)
		}
		parent, err = checkRestoreDirectory(filepath.Dir(parent), target, directories)
		if err != nil {
			return "", err
		}
	}
	return parent, nil
}

// Use the basename for candidates because the existing parent itself may use
// another spelling. The actual filesystem decides whether the candidate aliases.
func restoreNameKey(path string) string {
	return normalizeRestorePath(filepath.Base(path))
}

var restorePathFolder = cases.Fold()

func normalizeRestorePath(path string) string {
	return norm.NFC.String(restorePathFolder.String(norm.NFC.String(path)))
}

func findRestorePathAlias(dst *restorePath, candidates []restorePath, root, staging string) (*restorePath, error) {
	for i := range candidates {
		candidate := &candidates[i]
		if dst.path == candidate.path {
			return candidate, nil
		}
		if (dst.info == nil) != (candidate.info == nil) {
			continue
		}
		// Hard links share an inode but can still be distinct directory entries.
		if dst.info != nil && !os.SameFile(dst.info, candidate.info) {
			continue
		}
		if err := dst.resolveParent(); err != nil {
			return nil, err
		}
		if err := candidate.resolveParent(); err != nil {
			return nil, err
		}
		if !os.SameFile(dst.parentInfo, candidate.parentInfo) {
			continue
		}
		if dst.suffix == candidate.suffix {
			return candidate, nil
		}
		if normalizeRestorePath(dst.suffix) != normalizeRestorePath(candidate.suffix) {
			continue
		}
		probeParent := dst.parent
		if probeParent == root {
			probeParent = staging
		}
		alias, err := probeRestorePathAlias(probeParent, dst.suffix, candidate.suffix)
		if err != nil {
			return nil, err
		}
		if alias {
			return candidate, nil
		}
	}
	return nil, nil
}

func (p *restorePath) resolveParent() error {
	if p.parentInfo != nil {
		return nil
	}
	var err error
	p.parent, p.parentInfo, p.suffix, err = existingRestoreParent(p.path)
	return err
}

// existingRestoreParent finds the directory whose lookup rules govern the
// absent part of a destination path.
func existingRestoreParent(path string) (string, os.FileInfo, string, error) {
	for parent := filepath.Dir(path); ; parent = filepath.Dir(parent) {
		info, err := os.Stat(parent)
		if err == nil {
			suffix, err := filepath.Rel(parent, path)
			return parent, info, suffix, err
		}
		if !os.IsNotExist(err) || parent == filepath.Dir(parent) {
			return "", nil, "", fmt.Errorf("check parent directory %s: %w", parent, err)
		}
	}
}

// Probe the actual spellings in an isolated directory under the target parent.
func probeRestorePathAlias(parent, path, alias string) (same bool, err error) {
	probe, err := os.MkdirTemp(parent, restoreStagingPrefix)
	if err != nil {
		return false, fmt.Errorf("create path probe in %s: %w", parent, err)
	}
	defer func() {
		if rmErr := os.RemoveAll(probe); rmErr != nil && err == nil {
			err = fmt.Errorf("remove path probe %s: %w", probe, rmErr)
		}
	}()
	path = filepath.Join(probe, path)
	if err := os.MkdirAll(path, restoreDirMode); err != nil {
		return false, fmt.Errorf("create path probe %s: %w", path, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return false, fmt.Errorf("check path probe %s: %w", path, err)
	}
	alias = filepath.Join(probe, alias)
	aliasInfo, err := os.Stat(alias)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check path probe alias %s: %w", alias, err)
	}
	return os.SameFile(info, aliasInfo), nil
}

func (p *restorePlan) relPaths() []string {
	out := make([]string, 0, len(p.moves))
	for _, mv := range p.moves {
		out = append(out, mv.rel)
	}
	sort.Strings(out)
	return out
}

func (p *restorePlan) beadDirs() []string {
	out := make([]string, 0, len(p.beads))
	for agent := range p.beads {
		out = append(out, agent)
	}
	sort.Strings(out)
	return out
}

// planRestore walks the staged extraction and maps each member onto its data-dir
// destination. It reads the archive's hive-id while it is there, so the identity
// check runs off the same tree the moves come from rather than a second parse.
//
// Walking the extracted TREE rather than the manifest is deliberate: the tree is
// what Extract actually wrote, after its traversal and size guards, so a plan
// built from it cannot name a path Extract refused to create.
func planRestore(staging, dataDir string) (*restorePlan, error) {
	plan := &restorePlan{beads: map[string]struct{}{}}
	ignored := map[string]struct{}{}

	err := filepath.WalkDir(staging, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(staging, path)
		if relErr != nil || rel == "." {
			return relErr
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			// Extract only ever writes regular files; anything else in the
			// staging tree is not ours to move.
			ignored[filepath.ToSlash(rel)] = struct{}{}
			return nil
		}

		parts := strings.Split(filepath.ToSlash(rel), "/")
		switch {
		case parts[0] == spokePrefix && len(parts) == 2:
			name := parts[1]
			if name == hiveIDFile {
				id, readErr := readHiveID(path)
				if readErr != nil {
					return fmt.Errorf("read archive %s: %w", hiveIDFile, readErr)
				}
				plan.archiveHiveID = id
			}
			plan.moves = append(plan.moves, restoreMove{
				rel:    name,
				src:    path,
				dst:    filepath.Join(dataDir, name),
				secret: true, // config, identity and App keys — all owner-only
			})
		case parts[0] == beadSynthPrefix && len(parts) == 2 && strings.HasSuffix(parts[1], ".md"):
			relDst := filepath.Join(vaultsSubdir, beadSynthPrefix, parts[1])
			plan.moves = append(plan.moves, restoreMove{
				rel: relDst,
				src: path,
				dst: filepath.Join(dataDir, relDst),
				// Not secret: the archive mode is the synthesizer's own 0644
				// (beadSynthFactMode). Nothing re-applies ownership under
				// vaults/ at boot, so an owner-only restore from a different
				// uid would hide the facts from the synthesizer and reindex.
				secret: false,
			})
		case parts[0] == beadsPrefix && len(parts) >= 3:
			agent := parts[1]
			plan.beads[agent] = struct{}{}
			relDst := filepath.Join(append([]string{beadsSubdir}, parts[1:]...)...)
			plan.moves = append(plan.moves, restoreMove{
				rel: relDst,
				src: path,
				dst: filepath.Join(dataDir, relDst),
			})
		case parts[0] == nousPrefix && len(parts) >= 2:
			plan.nousFiles++
			relDst := filepath.Join(append([]string{nousSubdir}, parts[1:]...)...)
			plan.moves = append(plan.moves, restoreMove{
				rel: relDst,
				src: path,
				dst: filepath.Join(dataDir, relDst),
			})
		default:
			// MANIFEST.json lands here, as do a hub archive's hub/, secrets/
			// and spokes/ trees. Reported, never restored.
			ignored[filepath.ToSlash(rel)] = struct{}{}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan extracted archive: %w", err)
	}

	plan.ignored = make([]string, 0, len(ignored))
	for name := range ignored {
		plan.ignored = append(plan.ignored, name)
	}
	sort.Strings(plan.ignored)
	// Deterministic order so a dry run and the restore that follows it agree,
	// and so a failure part-way through is reproducible.
	sort.Slice(plan.moves, func(i, j int) bool { return plan.moves[i].rel < plan.moves[j].rel })
	return plan, nil
}

// identityRefusal returns a human-readable reason to refuse, or "" when the
// restore is identity-safe.
//
// Safe cases: the destination is fresh (no hive-id), or it already IS the
// archive's hive — the ordinary "restore my own hive" recovery.
//
// Refused: the destination holds a DIFFERENT identity (restoring would splice
// one hive's config, GitHub App keys and beads onto another's identity), or the
// archive has no hive-id to prove it belongs to a destination that does. The
// second case is refused rather than allowed because "cannot tell" is not the
// same as "verified safe" when the failure mode is a credential mix-up.
func identityRefusal(archiveID, existingID string) string {
	switch {
	case existingID == "":
		return ""
	case archiveID == existingID:
		return ""
	case archiveID == "":
		return fmt.Sprintf(
			"destination already belongs to hive %q but the archive carries no %s, "+
				"so this restore cannot be shown to be for that hive", existingID, hiveIDFile)
	default:
		return fmt.Sprintf(
			"destination already belongs to hive %q but the archive is for hive %q; "+
				"restoring would splice one hive's config and GitHub App keys onto another's identity",
			existingID, archiveID)
	}
}

// readHiveID reads a hive-id file, trimming surrounding whitespace so a trailing
// newline never reads as a different identity. A missing file is not an error:
// it is what a fresh destination looks like.
func readHiveID(path string) (string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(string(content)), nil
}

// lockRestoreDir takes a non-blocking exclusive flock(2) on the data directory
// itself, so no lock file is left behind and a dry run still writes nothing.
// The kernel drops the lock when the process exits, so a killed restore never
// blocks the next one, and its stranded staging directory is then free to
// sweep. It returns an error naming the cause when another restore holds it.
func lockRestoreDir(dataDir string) (func(), error) {
	f, err := os.Open(dataDir)
	if err != nil {
		return nil, fmt.Errorf("lock destination %s: %w", dataDir, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if err == syscall.EWOULDBLOCK {
			return nil, fmt.Errorf("another restore into %s is already running; wait for it to finish, then retry (nothing was changed)", dataDir)
		}
		return nil, fmt.Errorf("lock destination %s: %w", dataDir, err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

// sweepStaleStaging removes staging directories stranded by a restore that was
// killed before its deferred cleanup could run (SIGKILL, OOM, SIGINT, power
// loss). They hold the archive's decrypted contents, GitHub App keys included,
// and nothing else ever removes them. The prefix is created only by Restore.
// Symlinks are never followed: only real directories are removed.
func sweepStaleStaging(dataDir string, logger *slog.Logger) {
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		logger.Warn("spoke restore: could not scan for stale staging directories",
			"dir", dataDir, "err", err)
		return
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), restoreStagingPrefix) || !e.Type().IsDir() {
			continue
		}
		dir := filepath.Join(dataDir, e.Name())
		if err := os.RemoveAll(dir); err != nil {
			logger.Warn("spoke restore: could not remove stale staging directory",
				"dir", dir, "err", err)
			continue
		}
		logger.Warn("spoke restore: removed staging directory left by an interrupted restore",
			"dir", dir)
	}
}
