package config

// The private-file policy of pgMS's SSH files (specs/001-ssh-tunnel-login/research.md D11): every
// check runs on the handle that is then used, the leaf is opened no-follow
// below a directory handle retained from OpenPrivateDir, and a file is
// published by temp, sync, rename and directory sync. The OS primitives are
// fsPrims in fspolicy_<goos>.go.

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"github.com/radix29/gokit/fileutil"
	"github.com/radix29/gokit/secret"
)

// ErrSSHPlatformUnsupported refuses the SSH file operations off Linux, macOS
// and Windows: their file-identity and lock primitives are not verified there.
var ErrSSHPlatformUnsupported = errors.New("SSH connections are not supported on this platform")

// ErrLockBusy is a lock another process holds.
var ErrLockBusy = errors.New("the file is locked by another pgMS process")

// sshGOOS is runtime.GOOS, a variable for TestFSPrimsPlatformAllowlist.
var sshGOOS = runtime.GOOS

func checkSSHPlatform(goos string) error {
	switch goos {
	case "linux", "darwin", "windows":
		return nil
	}
	return ErrSSHPlatformUnsupported
}

// fsStep is the test seam called at each step of an open ("open", "opened"),
// a publish ("create", "write", "sync", "rename", "renamed", "dirsync"), a
// Sync ("barrier"), a key creation ("link"), a legacy lock's creation
// ("legacylock") and release ("unlock"), and after a confirmed overwrite's
// remove ("removed") with the target's name; an error fails that step.
var fsStep = func(step, name string) error { return nil }

// fileID is a file's identity: device (Windows: volume serial) and inode
// (file index).
type fileID struct{ dev, ino uint64 }

// fileFacts is what the policy checks of a file or directory, read from a
// handle (or, for lstat, a no-follow lookup).
type fileFacts struct {
	regular, dir, link, owned, private bool
	links                              uint64
	id                                 fileID
}

type openMode int

const (
	openRead   openMode = iota // existing file, read-only
	openCreate                 // exclusive create, owner-only
	openLock                   // open or create, read-write, for an OS lock
)

type fsPrims interface {
	openDir(path string) (fsDir, error)
}

// fsDir is a retained directory handle; names are single path elements.
type fsDir interface {
	facts() fileFacts
	open(name string, mode openMode) (*os.File, error)
	stat(f *os.File) (fileFacts, error)
	lstat(name string) (fileFacts, error)
	rename(from, to string) error
	// linkNoReplace publishes from as to, failing with fs.ErrExist when to
	// exists: a hard link on Unix, a write-through rename on Windows.
	linkNoReplace(from, to string) error
	// remove deletes name when ok, if not nil, accepts its facts.
	remove(name string, ok func(fileFacts) bool) error
	sync() error
	// flush makes name, open as f with identity id, durable and closes f.
	flush(name string, f *os.File, id fileID) error
	// lock takes f's exclusive OS lock without waiting: ErrLockBusy if held.
	lock(f *os.File) error
	close() error
}

// ruleChanged is the PolicyError rule of a file replaced while it was being
// opened: a reader may retry.
const ruleChanged = "changed while opening"

// PolicyError is a file refused by the policy: Name, then Rule.
type PolicyError struct{ Name, Rule string }

func (e *PolicyError) Error() string { return e.Name + " " + e.Rule }

// PublishError is a failed publish. Uncertain means the new content may be
// in place (the rename ran but was not made durable).
type PublishError struct {
	Name      string
	Uncertain bool
	Err       error
}

func (e *PublishError) Error() string {
	if e.Uncertain {
		return "writing " + e.Name + " may not have completed: " + e.Err.Error()
	}
	return "writing " + e.Name + ": " + e.Err.Error()
}

func (e *PublishError) Unwrap() error { return e.Err }

func policyRule(f fileFacts) string {
	switch {
	case f.link:
		return "is a link"
	case !f.regular:
		return "is not a regular file"
	case !f.owned:
		return "is not owned by the current user"
	case !f.private:
		return "is accessible to other users"
	}
	return ""
}

func linksRule(n uint64) string {
	return fmt.Sprintf("has unexpected hard links (%d); remove the extra links", n)
}

// PrivateDir is a checked directory (pgMS's config directory) held open, so
// every file below it is reached through the same directory.
type PrivateDir struct {
	path     string
	d        fsDir
	facts    fileFacts
	external bool   // a user-picked file's parent: no volume rule
	label    string // the name errors give, if not the path
}

// OpenPrivateDir creates path (0700) if missing and opens it: a directory,
// not a link, owned by the user and private to them.
func OpenPrivateDir(path string) (*PrivateDir, error) {
	if err := checkSSHPlatform(sshGOOS); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return nil, err
	}
	d, err := prims.openDir(path)
	if err != nil {
		return nil, err
	}
	f := d.facts()
	rule := ""
	switch {
	case f.link:
		rule = "is a link"
	case !f.dir:
		rule = "is not a directory"
	case !f.owned:
		rule = "is not owned by the current user"
	case !f.private:
		rule = "is accessible to other users"
	}
	if rule != "" {
		d.close()
		return nil, &PolicyError{path, rule}
	}
	return &PrivateDir{path: path, d: d, facts: f}, nil
}

func (p *PrivateDir) Close() error { return p.d.close() }

func (p *PrivateDir) name(name string) string {
	if p.label != "" {
		return p.label
	}
	return filepath.Join(p.path, name)
}

// open opens name in mode and checks the handle: a file that existed must
// not be a link or other non-regular file before the open, and the handle,
// the name before (if it existed) and after must be one file.
func (p *PrivateDir) open(name string, mode openMode) (*os.File, fileFacts, error) {
	pre, err := p.d.lstat(name)
	existed := err == nil
	if err != nil && (mode == openRead || !errors.Is(err, fs.ErrNotExist)) {
		return nil, fileFacts{}, err
	}
	if existed && mode != openCreate && (pre.link || !pre.regular) {
		return nil, fileFacts{}, &PolicyError{p.name(name), policyRule(fileFacts{link: pre.link})}
	}
	if err := fsStep("open", name); err != nil {
		return nil, fileFacts{}, err
	}
	f, err := p.d.open(name, mode)
	if err != nil {
		return nil, fileFacts{}, err
	}
	h, err := p.d.stat(f)
	if err == nil {
		err = fsStep("opened", name)
	}
	var post fileFacts
	if err == nil {
		post, err = p.d.lstat(name)
	}
	if err == nil {
		err = p.check(name, h)
	}
	if err == nil && (post.id != h.id || existed && pre.id != h.id) {
		err = &PolicyError{p.name(name), ruleChanged}
	}
	if err != nil {
		f.Close()
		if mode == openCreate && h.id != (fileID{}) {
			p.d.remove(name, sameFile(h.id))
		}
		return nil, fileFacts{}, err
	}
	return f, h, nil
}

func (p *PrivateDir) check(name string, h fileFacts) error {
	rule := policyRule(h)
	if rule == "" && !p.external && h.id.dev != p.facts.id.dev {
		rule = "is on another volume"
	}
	if rule != "" {
		return &PolicyError{p.name(name), rule}
	}
	return nil
}

// openOne is open, refusing a file with more than one link.
func (p *PrivateDir) openOne(name string, mode openMode) (*os.File, error) {
	f, h, err := p.open(name, mode)
	if err == nil && h.links != 1 {
		f.Close()
		return nil, &PolicyError{p.name(name), linksRule(h.links)}
	}
	return f, err
}

// OpenPrivate opens the existing file name for reading.
func (p *PrivateDir) OpenPrivate(name string) (*os.File, error) { return p.openOne(name, openRead) }

// CreatePrivate creates name exclusively, owner-only (fs.ErrExist if it exists).
func (p *PrivateDir) CreatePrivate(name string) (*os.File, error) {
	return p.openOne(name, openCreate)
}

// Publish replaces name with data durably: a private temp, written and
// synced, renamed over name, then the directory synced. A failure is not
// applied only when name is still what it was before (or still absent).
func (p *PrivateDir) Publish(name string, data []byte) error { return p.publish(name, data, nil) }

// publish is Publish, calling before, if set, right before the rename: its
// error fails the publish with name untouched.
func (p *PrivateDir) publish(name string, data []byte, before func() error) error {
	prev, err := p.d.lstat(name)
	absent := errors.Is(err, fs.ErrNotExist)
	if err != nil && !absent {
		return &PublishError{Name: p.name(name), Err: err}
	}
	err = fsStep("create", name)
	var tmp string
	var f *os.File
	var tmpFacts fileFacts
	if err == nil {
		tmp, f, tmpFacts, err = p.createTemp(name)
	}
	if err != nil {
		return &PublishError{Name: p.name(name), Err: err}
	}
	err = fsStep("write", name)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = fsStep("sync", name)
	}
	if err == nil {
		err = f.Sync()
	}
	f.Close()
	if err == nil {
		err = fsStep("rename", name)
	}
	if err == nil && before != nil {
		err = before()
	}
	if err == nil {
		err = p.sameName(tmp, tmpFacts.id)
	}
	if err == nil {
		err = p.d.rename(tmp, name)
		if err == nil {
			// Defence in depth: no step seam lies between rename and check.
			err = p.sameName(name, tmpFacts.id)
		}
	}
	if err == nil {
		err = fsStep("renamed", name)
	}
	if err == nil {
		err = fsStep("dirsync", name)
	}
	if err == nil {
		err = p.d.sync()
	}
	if err == nil {
		return nil
	}
	now, lerr := p.d.lstat(name)
	unchanged := absent && errors.Is(lerr, fs.ErrNotExist) || !absent && lerr == nil && now.id == prev.id
	p.d.remove(tmp, sameFile(tmpFacts.id))
	return &PublishError{Name: p.name(name), Uncertain: !unchanged, Err: err}
}

// sameName fails unless name is the file id.
func (p *PrivateDir) sameName(name string, id fileID) error {
	f, err := p.d.lstat(name)
	if err == nil && f.id != id {
		err = &PolicyError{p.name(name), "changed while writing"}
	}
	return err
}

// PublishPair publishes store, then marker only once store is durable, so no
// crash leaves the marker without its store.
func (p *PrivateDir) PublishPair(store string, storeData []byte, marker string, markerData []byte) error {
	if err := p.Publish(store, storeData); err != nil {
		return err
	}
	return p.Publish(marker, markerData)
}

// Sync makes f, opened by OpenPrivate as name, durable with the directory
// entry naming it — the barrier for a file another program wrote — and
// closes f.
func (p *PrivateDir) Sync(f *os.File, name string) error {
	h, err := p.d.stat(f)
	if err == nil {
		err = fsStep("barrier", name)
	}
	if err != nil {
		f.Close()
		return err
	}
	if err := p.d.flush(name, f, h.id); err != nil {
		return err
	}
	return p.d.sync()
}

// ReadOpenSSHFile reads an OpenSSH known_hosts file, which pgMS never
// writes: the user's ~/.ssh/known_hosts, or the system file. A missing file is
// empty; one not regular, owned by another principal or writable by one is
// a *PolicyError.
func ReadOpenSSHFile(path string, system bool) ([]byte, error) {
	if err := checkSSHPlatform(sshGOOS); err != nil {
		return nil, err
	}
	f, rule, err := openOpenSSH(path, system)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if rule != "" {
		return nil, &PolicyError{path, rule}
	}
	return io.ReadAll(f)
}

// createTemp creates name.tmp<digits> exclusively.
func (p *PrivateDir) createTemp(name string) (string, *os.File, fileFacts, error) {
	for {
		tmp := name + ".tmp" + strconv.FormatUint(uint64(rand.Uint32()), 10)
		f, h, err := p.open(tmp, openCreate)
		if !errors.Is(err, fs.ErrExist) {
			return tmp, f, h, err
		}
	}
}

// Lock opens or creates name and takes its exclusive OS lock, retrying for
// up to wait. The lock lasts until the file is closed or the process ends;
// it never expires and the file is never removed.
func (p *PrivateDir) Lock(name string, wait time.Duration) (*os.File, error) {
	deadline := time.Now().Add(wait)
	for {
		f, err := p.lockOnce(name, openLock)
		if !errors.Is(err, ErrLockBusy) || time.Now().After(deadline) {
			return f, err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// lockOnce opens name in mode (openLock, or openCreate for a lock that must
// be new) and tries its lock once.
func (p *PrivateDir) lockOnce(name string, mode openMode) (*os.File, error) {
	f, err := p.openOne(name, mode)
	if err != nil {
		return nil, err
	}
	h, err := p.d.stat(f)
	if err == nil {
		err = p.d.lock(f)
	}
	// Locked: name must still be the locked file (defence in depth: no step
	// seam lies between the lock and this check).
	if post, lerr := p.d.lstat(name); err == nil && (lerr != nil || post.id != h.id) {
		err = &PolicyError{p.name(name), ruleChanged}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

var keyTempPattern = regexp.MustCompile(`^` + regexp.QuoteMeta(keyFileName) + `\.tmp[0-9]+$`)

// ReadKey reads pgms.key through the policy. A key with two links and a
// pgms.key.tmp<digits> sibling naming the same file is an interrupted
// creation (pgMS's or gokit's CreateAtomic): the temp is removed and the key
// kept. Any other extra link fails closed.
func (p *PrivateDir) ReadKey() ([]byte, error) {
	f, h, err := p.open(keyFileName, openRead)
	if err != nil {
		return nil, err
	}
	if h.links == 2 {
		// The temp gone, a fresh handle must be the same, now single, file;
		// the retained one is closed first, as a pending delete waits for it.
		id := h.id
		p.removeKeyTemp(id)
		f.Close()
		if f, h, err = p.open(keyFileName, openRead); err != nil {
			return nil, err
		}
		if h.id != id { // defence in depth: open checks a swap itself
			f.Close()
			return nil, &PolicyError{p.name(keyFileName), ruleChanged}
		}
	}
	defer f.Close()
	if h.links != 1 {
		return nil, &PolicyError{p.name(keyFileName), linksRule(h.links)}
	}
	key, err := io.ReadAll(io.LimitReader(f, secret.KeySize+1))
	if err != nil {
		return nil, err
	}
	if len(key) != secret.KeySize {
		return nil, &secret.KeySizeError{Path: p.name(keyFileName), Size: len(key)}
	}
	return key, nil
}

// removeKeyTemp removes the key temp that is the file id, if any: with two
// links there is at most one.
func (p *PrivateDir) removeKeyTemp(id fileID) {
	entries, _ := os.ReadDir(p.path)
	ok := func(f fileFacts) bool { return policyRule(f) == "" && f.id == id }
	for _, e := range entries {
		if keyTempPattern.MatchString(e.Name()) && p.d.remove(e.Name(), ok) == nil {
			p.d.sync()
			return
		}
	}
}

// removeStaleTemps removes the temps pat names that a crashed write left,
// older than fileutil.StaleTempAge, through the retained directory: no
// link is followed, and only a file the policy accepts is removed.
func (p *PrivateDir) removeStaleTemps(pat *regexp.Regexp) {
	entries, _ := os.ReadDir(p.path)
	for _, e := range entries {
		if !pat.MatchString(e.Name()) {
			continue
		}
		if fi, err := e.Info(); err == nil && fi.Mode().IsRegular() && time.Since(fi.ModTime()) >= fileutil.StaleTempAge {
			p.d.remove(e.Name(), func(f fileFacts) bool { return policyRule(f) == "" })
		}
	}
}

// ReadKeyFile reads an SSH private key file the user named: its directory
// opened no-follow, the file no-follow, regular, owned by the user and
// private. Errors name the field, never the path.
func ReadKeyFile(path string) ([]byte, error) {
	if err := checkSSHPlatform(sshGOOS); err != nil {
		return nil, err
	}
	b, err := readKeyFile(path)
	var pe *PolicyError
	switch {
	case err == nil:
		return b, nil
	case errors.As(err, &pe) && pe.Name == "Key file":
		return nil, err
	case errors.As(err, &pe):
		return nil, &PolicyError{"Key file", ruleChanged}
	case errors.Is(err, fs.ErrNotExist):
		return nil, &PolicyError{"Key file", "does not exist"}
	}
	return nil, &PolicyError{"Key file", "cannot be read"}
}

func readKeyFile(path string) ([]byte, error) {
	d, err := prims.openDir(filepath.Dir(path))
	if errors.Is(err, syscall.ELOOP) {
		return nil, &PolicyError{"Key file", "is under a link"} // Unix: the O_NOFOLLOW open
	}
	if err != nil {
		return nil, err
	}
	defer d.close()
	if df := d.facts(); df.link || !df.dir {
		return nil, &PolicyError{"Key file", "is under a link"}
	}
	p := &PrivateDir{path: filepath.Dir(path), d: d, external: true, label: "Key file"}
	f, _, err := p.open(filepath.Base(path), openRead)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxKeyFile+1))
	if err == nil && len(b) > maxKeyFile {
		return nil, &PolicyError{"Key file", "is too large"}
	}
	return b, err
}

// maxKeyFile bounds an SSH private key file read.
const maxKeyFile = 1 << 20

// errFileChanged is a confirmed overwrite whose name reappeared between the
// remove and the create.
var errFileChanged = errors.New("file changed while saving; not saved")

// WriteUserFile writes data to path, a file the user picked, below its
// parent opened no-follow: an exclusive owner-only create, never temp and
// rename. replace is the user's confirmed overwrite: an existing regular
// file is first removed no-follow, and a name that reappears before the
// create fails with errFileChanged. Errors name path.
func WriteUserFile(path string, data []byte, replace bool) error {
	if err := checkSSHPlatform(sshGOOS); err != nil {
		return err
	}
	dir, base := filepath.Dir(path), filepath.Base(path)
	d, err := prims.openDir(dir)
	if errors.Is(err, syscall.ELOOP) {
		return &PolicyError{path, "is under a link"}
	}
	if err != nil {
		return err
	}
	defer d.close()
	if df := d.facts(); df.link || !df.dir {
		return &PolicyError{path, "is under a link"}
	}
	if replace {
		pre, err := d.lstat(base)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return err
		case pre.link || !pre.regular:
			return &PolicyError{path, policyRule(fileFacts{link: pre.link})}
		default:
			if err := fsStep("remove", base); err != nil {
				return err
			}
			if err := d.remove(base, sameFile(pre.id)); err != nil {
				return err
			}
		}
		if err := fsStep("removed", base); err != nil {
			return err
		}
	}
	p := &PrivateDir{path: dir, d: d, external: true, label: path}
	f, h, err := p.open(base, openCreate)
	if replace && errors.Is(err, fs.ErrExist) {
		return errFileChanged
	}
	if err != nil {
		return err
	}
	if err = fsStep("write", base); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = fsStep("sync", base)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		d.remove(base, sameFile(h.id))
	}
	return err
}
