//go:build linux || darwin

package config

import (
	"os"
	"syscall"
)

// openOpenSSH opens an OpenSSH input following links, non-blocking until
// it is known to be a regular file, and returns the rule it breaks: the
// user file is owned by the user, the system file by root; neither is
// writable by group or others.
func openOpenSSH(path string, system bool) (*os.File, string, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, "", &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		f.Close()
		return nil, "", err
	}
	owner := uint32(os.Geteuid())
	if system {
		owner = 0
	}
	switch {
	case uint32(st.Mode)&syscall.S_IFMT != syscall.S_IFREG:
		return f, "is not a regular file", nil
	case st.Uid != owner:
		return f, "has an unexpected owner", nil
	case st.Mode&0o022 != 0:
		return f, "is writable by other users", nil
	}
	return f, "", syscall.SetNonblock(fd, false)
}

// syncFile makes f durable and closes it.
func syncFile(f *os.File) error {
	defer f.Close()
	return f.Sync()
}
