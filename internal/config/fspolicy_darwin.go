package config

// macOS has no Openat or Renameat in package syscall: every leaf operation
// goes by path, between checks that the path still names the held directory.

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

var prims fsPrims = darwinPrims{}

type darwinPrims struct{}

type darwinDir struct {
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

func (darwinPrims) openDir(path string) (fsDir, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	return &darwinDir{path, fd, statFacts(&st)}, nil
}

func (d *darwinDir) facts() fileFacts { return d.f }

// same fails unless the directory path still names the held directory.
func (d *darwinDir) same() error {
	var st syscall.Stat_t
	if err := syscall.Lstat(d.path, &st); err != nil {
		return err
	}
	if statFacts(&st).id != d.f.id {
		return &PolicyError{d.path, "changed while opening"}
	}
	return nil
}

// do runs op on the path of name between two directory checks.
func (d *darwinDir) do(name string, op func(path string) error) error {
	if err := d.same(); err != nil {
		return err
	}
	if err := op(filepath.Join(d.path, name)); err != nil {
		return err
	}
	return d.same()
}

func (d *darwinDir) open(name string, mode openMode) (*os.File, error) {
	flags := syscall.O_NOFOLLOW | syscall.O_NONBLOCK | syscall.O_CLOEXEC
	switch mode {
	case openRead:
		flags |= syscall.O_RDONLY
	case openCreate:
		flags |= syscall.O_RDWR | syscall.O_CREAT | syscall.O_EXCL
	case openLock:
		flags |= syscall.O_RDWR | syscall.O_CREAT
	}
	fd := -1
	err := d.do(name, func(path string) (err error) {
		fd, err = syscall.Open(path, flags, 0o600)
		return err
	})
	if err != nil {
		if fd >= 0 {
			syscall.Close(fd)
		}
		return nil, &os.PathError{Op: "open", Path: filepath.Join(d.path, name), Err: err}
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err == nil && st.Mode&syscall.S_IFMT == syscall.S_IFREG {
		syscall.SetNonblock(fd, false)
	}
	return os.NewFile(uintptr(fd), filepath.Join(d.path, name)), nil
}

func (d *darwinDir) stat(f *os.File) (fileFacts, error) {
	var st syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &st); err != nil {
		return fileFacts{}, err
	}
	return statFacts(&st), nil
}

func (d *darwinDir) lstat(name string) (fileFacts, error) {
	var st syscall.Stat_t
	err := d.do(name, func(path string) error { return syscall.Lstat(path, &st) })
	if err != nil {
		return fileFacts{}, &os.PathError{Op: "lstat", Path: filepath.Join(d.path, name), Err: err}
	}
	return statFacts(&st), nil
}

func (d *darwinDir) rename(from, to string) error {
	return d.do(from, func(path string) error { return syscall.Rename(path, filepath.Join(d.path, to)) })
}

func (d *darwinDir) linkNoReplace(from, to string) error {
	return d.do(from, func(path string) error { return syscall.Link(path, filepath.Join(d.path, to)) })
}

func (d *darwinDir) remove(name string, ok func(fileFacts) bool) error {
	if ok != nil {
		f, err := d.lstat(name)
		if err != nil {
			return err
		}
		if !ok(f) {
			return &PolicyError{filepath.Join(d.path, name), "changed while opening"}
		}
	}
	return d.do(name, syscall.Unlink)
}

func (d *darwinDir) sync() error { return syscall.Fsync(d.fd) }

func (d *darwinDir) flush(_ string, f *os.File, _ fileID) error { return syncFile(f) }

func (d *darwinDir) lock(f *os.File) error {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return ErrLockBusy
	}
	return err
}

func (d *darwinDir) close() error { return syscall.Close(d.fd) }
