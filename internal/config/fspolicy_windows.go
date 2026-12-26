package config

// Windows primitives of the private-file policy. A file is private when its
// owner is the user and its DACL allows only the user, SYSTEM and
// Administrators (deny entries are fine); new files get exactly that,
// protected, descriptor. The directory handle is held without delete
// sharing, so the directory cannot be renamed or removed while open, and
// the leaf is reached by path below it, never through a reparse point.
// MoveFileEx's write-through is the rename barrier: sync is a no-op.

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"
	"unsafe"
)

var (
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	advapi32 = syscall.NewLazyDLL("advapi32.dll")

	procMoveFileExW                = kernel32.NewProc("MoveFileExW")
	procLockFileEx                 = kernel32.NewProc("LockFileEx")
	procSetFileInformationByHandle = kernel32.NewProc("SetFileInformationByHandle")
	procGetSecurityInfo            = advapi32.NewProc("GetSecurityInfo")
	procSDDLToSD                   = advapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
)

const (
	seFileObject             = 1
	ownerSecurityInformation = 1
	daclSecurityInformation  = 4
	sddlRevision1            = 1

	readControl        = 0x20000
	deleteAccess       = 0x10000
	fileReadAttributes = 0x80
	fileListDirectory  = 0x1

	moveFileReplaceExisting = 1
	moveFileWriteThrough    = 8
	lockfileExclusiveLock   = 2
	lockfileFailImmediately = 1
	errorLockViolation      = syscall.Errno(33)

	fileDispositionInfo    = 4
	fileDispositionInfoEx  = 21
	dispositionDeletePOSIX = 1 | 2 // FILE_DISPOSITION_FLAG_DELETE | _POSIX_SEMANTICS

	aceAllowed     = 0
	aceDenied      = 1
	aceInheritOnly = 0x08

	sidSystem = "S-1-5-18"
	sidAdmins = "S-1-5-32-544"

	shareAll   = syscall.FILE_SHARE_READ | syscall.FILE_SHARE_WRITE | syscall.FILE_SHARE_DELETE
	noFollow   = syscall.FILE_FLAG_OPEN_REPARSE_POINT
	anyObject  = noFollow | syscall.FILE_FLAG_BACKUP_SEMANTICS
	metaAccess = readControl | fileReadAttributes
)

var prims fsPrims = winPrims{}

type winPrims struct{}

type winDir struct {
	path string
	h    syscall.Handle
	f    fileFacts
}

func createFile(path string, access, share uint32, sa *syscall.SecurityAttributes, disp, flags uint32) (syscall.Handle, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return syscall.InvalidHandle, err
	}
	h, err := syscall.CreateFile(p, access, share, sa, disp, flags, 0)
	if err != nil {
		return syscall.InvalidHandle, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return h, nil
}

func (winPrims) openDir(path string) (fsDir, error) {
	// No FILE_SHARE_DELETE: nobody renames the directory while it is held.
	// Sharing binds only a handle with data access, hence fileListDirectory.
	h, err := createFile(path, metaAccess|fileListDirectory, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE, nil, syscall.OPEN_EXISTING, anyObject)
	if err != nil {
		return nil, err
	}
	f, err := handleFacts(h)
	if err != nil {
		syscall.CloseHandle(h)
		return nil, err
	}
	return &winDir{path, h, f}, nil
}

// handleFacts reads h's type, identity, links, owner and DACL.
func handleFacts(h syscall.Handle) (fileFacts, error) {
	var i syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(h, &i); err != nil {
		return fileFacts{}, err
	}
	t, err := syscall.GetFileType(h)
	if err != nil {
		return fileFacts{}, err
	}
	f := fileFacts{
		dir:   i.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY != 0,
		link:  i.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0,
		links: uint64(i.NumberOfLinks),
		id:    fileID{uint64(i.VolumeSerialNumber), uint64(i.FileIndexHigh)<<32 | uint64(i.FileIndexLow)},
	}
	f.regular = !f.dir && !f.link && t == syscall.FILE_TYPE_DISK
	f.owned, f.private, err = security(h)
	return f, err
}

// security reports whether h's owner is the user and its DACL private.
func security(h syscall.Handle) (owned, private bool, err error) {
	user, err := userSID()
	if err != nil {
		return false, false, err
	}
	var owner *syscall.SID
	var dacl, sd unsafe.Pointer
	if r, _, _ := procGetSecurityInfo.Call(uintptr(h), seFileObject, ownerSecurityInformation|daclSecurityInformation,
		uintptr(unsafe.Pointer(&owner)), 0, uintptr(unsafe.Pointer(&dacl)), 0, uintptr(unsafe.Pointer(&sd))); r != 0 {
		return false, false, syscall.Errno(r)
	}
	defer syscall.LocalFree(syscall.Handle(sd))
	o, err := owner.String()
	return o == user, daclPrivate(dacl, user), err
}

// daclPrivate reports whether only the user, SYSTEM and Administrators are
// granted anything.
func daclPrivate(acl unsafe.Pointer, user string) bool {
	return daclGrantsOnly(acl, ^uint32(0), user, sidSystem, sidAdmins)
}

// daclGrantsOnly parses an ACL: header (AceCount at 4, 8 bytes), then ACEs
// of type, flags, size, mask at 4 and SID at 8. It reports whether only sids
// are granted any right in mask. A null DACL grants everyone.
func daclGrantsOnly(acl unsafe.Pointer, mask uint32, sids ...string) bool {
	if acl == nil {
		return false
	}
	ace := unsafe.Add(acl, 8)
	for range *(*uint16)(unsafe.Add(acl, 4)) {
		typ, flags := *(*byte)(ace), *(*byte)(unsafe.Add(ace, 1))
		switch {
		case flags&aceInheritOnly != 0, typ == aceDenied:
		case typ == aceAllowed:
			if *(*uint32)(unsafe.Add(ace, 4))&mask == 0 {
				break
			}
			sid, _ := (*syscall.SID)(unsafe.Add(ace, 8)).String()
			if !slices.Contains(sids, sid) {
				return false
			}
		default:
			return false
		}
		ace = unsafe.Add(ace, *(*uint16)(unsafe.Add(ace, 2)))
	}
	return true
}

// writeRights are the rights that change a file's data, attributes or
// security: FILE_WRITE_DATA, FILE_APPEND_DATA, FILE_WRITE_EA,
// FILE_WRITE_ATTRIBUTES, WRITE_DAC, WRITE_OWNER, GENERIC_ALL, GENERIC_WRITE.
const writeRights = 0x2 | 0x4 | 0x10 | 0x100 | 0x40000 | 0x80000 | 0x10000000 | 0x40000000

// openOpenSSH opens an OpenSSH input following links and returns the rule
// it breaks: the user file is owned by the user, Administrators or SYSTEM,
// the system file by Administrators; only those may write either.
func openOpenSSH(path string, system bool) (*os.File, string, error) {
	h, err := createFile(path, syscall.GENERIC_READ, shareAll, nil, syscall.OPEN_EXISTING, 0)
	if err != nil {
		return nil, "", err
	}
	f := os.NewFile(uintptr(h), path)
	ff, err := handleFacts(h)
	if err != nil {
		f.Close()
		return nil, "", err
	}
	user, err := userSID()
	var owner *syscall.SID
	var dacl, sd unsafe.Pointer
	if r, _, _ := procGetSecurityInfo.Call(uintptr(h), seFileObject, ownerSecurityInformation|daclSecurityInformation,
		uintptr(unsafe.Pointer(&owner)), 0, uintptr(unsafe.Pointer(&dacl)), 0, uintptr(unsafe.Pointer(&sd))); err == nil && r != 0 {
		err = syscall.Errno(r)
	}
	if err != nil {
		f.Close()
		return nil, "", err
	}
	defer syscall.LocalFree(syscall.Handle(sd))
	o, _ := owner.String()
	owners, writers := []string{user, sidAdmins, sidSystem}, []string{user, sidAdmins, sidSystem}
	if system {
		owners, writers = []string{sidAdmins}, []string{sidAdmins, sidSystem}
	}
	switch {
	case !ff.regular:
		return f, "is not a regular file", nil
	case !slices.Contains(owners, o):
		return f, "has an unexpected owner", nil
	case !daclGrantsOnly(dacl, writeRights, writers...):
		return f, "is writable by other users", nil
	}
	return f, "", nil
}

// flush closes f, whose handle shares no writing, and makes name durable
// through a write handle that must be the same file.
func (d *winDir) flush(name string, f *os.File, id fileID) error {
	f.Close()
	h, err := createFile(d.join(name), syscall.GENERIC_READ|syscall.GENERIC_WRITE, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_DELETE, nil, syscall.OPEN_EXISTING, noFollow)
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(h)
	ff, err := handleFacts(h)
	if err == nil && (ff.id != id || policyRule(ff) != "") {
		err = &PolicyError{d.join(name), "changed while opening"}
	}
	if err == nil {
		err = syscall.FlushFileBuffers(h)
	}
	return err
}

func userSID() (string, error) {
	tok, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		return "", err
	}
	defer tok.Close()
	u, err := tok.GetTokenUser()
	if err != nil {
		return "", err
	}
	return u.User.Sid.String()
}

func (d *winDir) facts() fileFacts { return d.f }

func (d *winDir) join(name string) string { return filepath.Join(d.path, name) }

// recheck fails closed when d.path no longer resolves to the held directory:
// a junction along it was retargeted after openDir. It runs before every
// open, move and remove by name.
func (d *winDir) recheck() error {
	h, err := createFile(d.path, metaAccess, shareAll, nil, syscall.OPEN_EXISTING, anyObject)
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(h)
	var i syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(h, &i); err != nil {
		return err
	}
	if (fileID{uint64(i.VolumeSerialNumber), uint64(i.FileIndexHigh)<<32 | uint64(i.FileIndexLow)}) != d.f.id {
		return &PolicyError{d.path, ruleChanged}
	}
	return nil
}

func (d *winDir) open(name string, mode openMode) (*os.File, error) {
	access, share, disp := uint32(syscall.GENERIC_READ), uint32(syscall.FILE_SHARE_READ|syscall.FILE_SHARE_DELETE), uint32(syscall.OPEN_EXISTING)
	var sa *syscall.SecurityAttributes
	if mode != openRead {
		access, share, disp = syscall.GENERIC_READ|syscall.GENERIC_WRITE, shareAll, syscall.CREATE_NEW
		if mode == openLock {
			disp = syscall.OPEN_ALWAYS
		}
		var err error
		if sa, err = privateSA(); err != nil {
			return nil, err
		}
		defer syscall.LocalFree(syscall.Handle(sa.SecurityDescriptor))
	}
	if err := d.recheck(); err != nil {
		return nil, err
	}
	h, err := createFile(d.join(name), access, share, sa, disp, noFollow)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), d.join(name)), nil
}

// privateSA is the owner-only descriptor of a new file; the caller frees
// SecurityDescriptor with LocalFree.
func privateSA() (*syscall.SecurityAttributes, error) {
	user, err := userSID()
	if err != nil {
		return nil, err
	}
	sddl, _ := syscall.UTF16PtrFromString("O:" + user + "D:P(A;;FA;;;" + user + ")(A;;FA;;;SY)(A;;FA;;;BA)")
	var sd uintptr
	if r, _, err := procSDDLToSD.Call(uintptr(unsafe.Pointer(sddl)), sddlRevision1, uintptr(unsafe.Pointer(&sd)), 0); r == 0 {
		return nil, err
	}
	return &syscall.SecurityAttributes{Length: uint32(unsafe.Sizeof(syscall.SecurityAttributes{})), SecurityDescriptor: sd}, nil
}

func (d *winDir) stat(f *os.File) (fileFacts, error) { return handleFacts(syscall.Handle(f.Fd())) }

func (d *winDir) lstat(name string) (fileFacts, error) {
	h, err := createFile(d.join(name), metaAccess, shareAll, nil, syscall.OPEN_EXISTING, anyObject)
	if err != nil {
		return fileFacts{}, err
	}
	defer syscall.CloseHandle(h)
	return handleFacts(h)
}

// move is MoveFileEx, retrying for up to 500 ms while the target is held
// open: replacing an open file is refused with access denied.
func (d *winDir) move(from, to string, flags uintptr) error {
	f, _ := syscall.UTF16PtrFromString(d.join(from))
	t, _ := syscall.UTF16PtrFromString(d.join(to))
	if err := d.recheck(); err != nil {
		return err
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for {
		r, _, err := procMoveFileExW.Call(uintptr(unsafe.Pointer(f)), uintptr(unsafe.Pointer(t)), flags|moveFileWriteThrough)
		if r != 0 {
			return nil
		}
		if !errors.Is(err, syscall.ERROR_ACCESS_DENIED) || time.Now().After(deadline) {
			return &os.LinkError{Op: "rename", Old: d.join(from), New: d.join(to), Err: err}
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (d *winDir) rename(from, to string) error { return d.move(from, to, moveFileReplaceExisting) }

func (d *winDir) linkNoReplace(from, to string) error { return d.move(from, to, 0) }

// remove deletes name through its own handle, which shares no writing: the
// caller closes any write handle of its own first.
func (d *winDir) remove(name string, ok func(fileFacts) bool) error {
	if err := d.recheck(); err != nil {
		return err
	}
	h, err := createFile(d.join(name), deleteAccess|metaAccess, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_DELETE, nil, syscall.OPEN_EXISTING, anyObject)
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(h)
	if ok != nil {
		f, err := handleFacts(h)
		if err != nil {
			return err
		}
		if !ok(f) {
			return &PolicyError{d.join(name), "changed while opening"}
		}
	}
	flags := uint32(dispositionDeletePOSIX)
	if r, _, _ := procSetFileInformationByHandle.Call(uintptr(h), fileDispositionInfoEx, uintptr(unsafe.Pointer(&flags)), 4); r != 0 {
		return nil
	}
	del := byte(1)
	if r, _, err := procSetFileInformationByHandle.Call(uintptr(h), fileDispositionInfo, uintptr(unsafe.Pointer(&del)), 1); r == 0 {
		return err
	}
	return nil
}

func (d *winDir) sync() error { return nil }

func (d *winDir) lock(f *os.File) error {
	var ov syscall.Overlapped
	r, _, err := procLockFileEx.Call(f.Fd(), lockfileExclusiveLock|lockfileFailImmediately, 0, 1, 0, uintptr(unsafe.Pointer(&ov)))
	if r != 0 {
		return nil
	}
	if errors.Is(err, errorLockViolation) {
		return ErrLockBusy
	}
	return err
}

func (d *winDir) close() error { return syscall.CloseHandle(d.h) }
