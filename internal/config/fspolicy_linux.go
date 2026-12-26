package config

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

var prims fsPrims = linuxPrims{}

type linuxPrims struct{}

type linuxDir struct {
	path string
	fd   int
	f    fileFacts
}

func statFacts(st *syscall.Stat_t) fileFacts {
	mode := uint32(st.Mode) & syscall.S_IFMT
	return fileFacts{
		regular: mode == syscall.S_IFREG,
		dir:     mode == syscall.S_IFDIR,
		link:    mode == syscall.S_IFLNK,
		owned:   st.Uid == uint32(os.Geteuid()),
		private: st.Mode&0o077 == 0,
		links:   uint64(st.Nlink),
		id:      fileID{uint64(st.Dev), uint64(st.Ino)},
	}
}

func (linuxPrims) openDir(path string) (fsDir, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	return &linuxDir{path, fd, statFacts(&st)}, nil
}

func (d *linuxDir) facts() fileFacts { return d.f }

func (d *linuxDir) open(name string, mode openMode) (*os.File, error) {
	flags := syscall.O_NOFOLLOW | syscall.O_NONBLOCK | syscall.O_CLOEXEC
	switch mode {
	case openRead:
		flags |= syscall.O_RDONLY
	case openCreate:
		flags |= syscall.O_RDWR | syscall.O_CREAT | syscall.O_EXCL
	case openLock:
		flags |= syscall.O_RDWR | syscall.O_CREAT
	}
	fd, err := syscall.Openat(d.fd, name, flags, 0o600)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: filepath.Join(d.path, name), Err: err}
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err == nil && st.Mode&syscall.S_IFMT == syscall.S_IFREG {
		syscall.SetNonblock(fd, false)
	}
	return os.NewFile(uintptr(fd), filepath.Join(d.path, name)), nil
}

func (d *linuxDir) stat(f *os.File) (fileFacts, error) {
	var st syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &st); err != nil {
		return fileFacts{}, err
	}
	return statFacts(&st), nil
}

// lstat has no Fstatat in package syscall: the path lookup is checked against
// the handle's identity by every caller.
func (d *linuxDir) lstat(name string) (fileFacts, error) {
	var st syscall.Stat_t
	if err := syscall.Lstat(filepath.Join(d.path, name), &st); err != nil {
		return fileFacts{}, &os.PathError{Op: "lstat", Path: filepath.Join(d.path, name), Err: err}
	}
	return statFacts(&st), nil
}

func (d *linuxDir) rename(from, to string) error { return syscall.Renameat(d.fd, from, d.fd, to) }

// linkNoReplace links by path: package syscall has no Linkat.
func (d *linuxDir) linkNoReplace(from, to string) error {
	return syscall.Link(filepath.Join(d.path, from), filepath.Join(d.path, to))
}

func (d *linuxDir) remove(name string, ok func(fileFacts) bool) error {
	if ok != nil {
		f, err := d.lstat(name)
		if err != nil {
			return err
		}
		if !ok(f) {
			return &PolicyError{filepath.Join(d.path, name), "changed while opening"}
		}
	}
	return syscall.Unlinkat(d.fd, name)
}

func (d *linuxDir) sync() error { return syscall.Fsync(d.fd) }

func (d *linuxDir) flush(_ string, f *os.File, _ fileID) error { return syncFile(f) }

func (d *linuxDir) lock(f *os.File) error {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return ErrLockBusy
	}
	return err
}

func (d *linuxDir) close() error { return syscall.Close(d.fd) }
