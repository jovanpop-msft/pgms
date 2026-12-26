package config

import (
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

var (
	procGetNamedSecurityInfoW = advapi32.NewProc("GetNamedSecurityInfoW")
	procSDToString            = advapi32.NewProc("ConvertSecurityDescriptorToStringSecurityDescriptorW")
)

// sddlOf is path's owner and DACL in SDDL, read through advapi32 rather than
// fspolicy_windows.go's own reader.
func sddlOf(t *testing.T, path string) string {
	t.Helper()
	p, _ := syscall.UTF16PtrFromString(path)
	var sd uintptr
	if r, _, _ := procGetNamedSecurityInfoW.Call(uintptr(unsafe.Pointer(p)), seFileObject,
		ownerSecurityInformation|daclSecurityInformation, 0, 0, 0, 0, uintptr(unsafe.Pointer(&sd))); r != 0 {
		t.Fatalf("GetNamedSecurityInfoW: %v", syscall.Errno(r))
	}
	defer syscall.LocalFree(syscall.Handle(sd))
	var s *uint16
	if r, _, err := procSDToString.Call(sd, sddlRevision1, ownerSecurityInformation|daclSecurityInformation,
		uintptr(unsafe.Pointer(&s)), 0); r == 0 {
		t.Fatalf("ConvertSecurityDescriptorToStringSecurityDescriptorW: %v", err)
	}
	defer syscall.LocalFree(syscall.Handle(unsafe.Pointer(s)))
	n := 0
	for p := unsafe.Pointer(s); *(*uint16)(p) != 0; p = unsafe.Add(p, 2) {
		n++
	}
	return syscall.UTF16ToString(unsafe.Slice(s, n))
}

// checkPrivateSDDL asserts the descriptor pgMS creates: owner the user, a
// protected DACL granting full access to the user, SYSTEM and Administrators
// and nobody else.
func checkPrivateSDDL(t *testing.T, path string) {
	t.Helper()
	tok, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		t.Fatal(err)
	}
	defer tok.Close()
	tu, err := tok.GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	user, _ := tu.User.Sid.String()
	sddl := sddlOf(t, path)
	owner, dacl, _ := strings.Cut(strings.TrimPrefix(sddl, "O:"), "D:")
	if owner != user || !strings.HasPrefix(dacl, "P") {
		t.Fatalf("%s: SDDL %s, want owner %s and a protected DACL", filepath.Base(path), sddl, user)
	}
	var sids []string
	for _, m := range regexp.MustCompile(`\(([^)]*)\)`).FindAllStringSubmatch(dacl, -1) {
		f := strings.Split(m[1], ";")
		if f[0] != "A" || f[2] != "FA" {
			t.Fatalf("%s: ACE %s, want full-access allow entries only", filepath.Base(path), m[1])
		}
		sids = append(sids, f[5])
	}
	slices.Sort(sids)
	want := []string{"BA", "SY", user}
	slices.Sort(want)
	if !slices.Equal(sids, want) {
		t.Fatalf("%s: DACL grants %v, want %v", filepath.Base(path), sids, want)
	}
}

// icacls runs icacls.exe on path.
func icacls(t *testing.T, path string, args ...string) {
	t.Helper()
	if out, err := exec.Command("icacls", append([]string{path}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("icacls %v: %v: %s", args, err, out)
	}
}

func TestTrustStoreDACL(t *testing.T) {
	const everyoneRead = "*S-1-1-0:(R)"
	t.Run("create", func(t *testing.T) {
		p, dir := privateDir(t)
		writePrivate(t, p, "known_hosts", "x")
		checkPrivateSDDL(t, filepath.Join(dir, "known_hosts"))
	})
	t.Run("replace", func(t *testing.T) {
		p, dir := privateDir(t)
		os.WriteFile(filepath.Join(dir, "known_hosts"), []byte("old"), 0o600)
		if err := p.Publish("known_hosts", []byte("new")); err != nil {
			t.Fatal(err)
		}
		checkPrivateSDDL(t, filepath.Join(dir, "known_hosts"))
	})
	t.Run("lock", func(t *testing.T) {
		p, dir := privateDir(t)
		f, err := p.Lock("known_hosts.lock", 0)
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
		checkPrivateSDDL(t, filepath.Join(dir, "known_hosts.lock"))
	})
	t.Run("inherited_private_accepted", func(t *testing.T) {
		p, dir := privateDir(t)
		os.WriteFile(filepath.Join(dir, "known_hosts"), []byte("x"), 0o600)
		if _, err := readPrivate(p, "known_hosts"); err != nil {
			t.Fatalf("a file inheriting the private DACL refused: %v", err)
		}
	})
	t.Run("file_grant_refused", func(t *testing.T) {
		p, dir := privateDir(t)
		writePrivate(t, p, "known_hosts", "x")
		icacls(t, filepath.Join(dir, "known_hosts"), "/grant", everyoneRead)
		if _, err := readPrivate(p, "known_hosts"); err == nil || !strings.Contains(err.Error(), "accessible to other users") {
			t.Fatalf("Everyone-readable store = %v", err)
		}
	})
	t.Run("deny_entry_accepted", func(t *testing.T) {
		p, dir := privateDir(t)
		writePrivate(t, p, "known_hosts", "x")
		// DE: a right a read never asks for; (W) also denies SYNCHRONIZE.
		icacls(t, filepath.Join(dir, "known_hosts"), "/deny", "*S-1-1-0:(DE)")
		if _, err := readPrivate(p, "known_hosts"); err != nil {
			t.Fatalf("a deny entry refused: %v", err)
		}
	})
	t.Run("null_dacl_refused", func(t *testing.T) {
		p, dir := privateDir(t)
		writePrivate(t, p, "known_hosts", "x")
		name, _ := syscall.UTF16PtrFromString(filepath.Join(dir, "known_hosts"))
		if r, _, _ := advapi32.NewProc("SetNamedSecurityInfoW").Call(uintptr(unsafe.Pointer(name)), seFileObject,
			daclSecurityInformation, 0, 0, 0, 0); r != 0 {
			t.Fatalf("SetNamedSecurityInfoW: %v", syscall.Errno(r))
		}
		if _, err := readPrivate(p, "known_hosts"); err == nil || !strings.Contains(err.Error(), "accessible to other users") {
			t.Fatalf("null-DACL store = %v", err)
		}
	})
	t.Run("inherit_only_accepted", func(t *testing.T) {
		dir := t.TempDir()
		icacls(t, dir, "/grant", "*S-1-1-0:(OI)(CI)(IO)(R)")
		p, err := OpenPrivateDir(dir)
		if err != nil {
			t.Fatalf("an inherit-only grant refused: %v", err)
		}
		p.Close()
	})
	t.Run("unknown_ace_refused", func(t *testing.T) {
		user, _ := userSID()
		sid, err := syscall.StringToSid(user)
		if err != nil {
			t.Fatal(err)
		}
		// 9: ACCESS_ALLOWED_CALLBACK, a type the parser does not know.
		for typ, want := range map[byte]bool{aceAllowed: true, 9: false} {
			if acl := aclOf(typ, sid); daclPrivate(unsafe.Pointer(&acl[0]), user) != want {
				t.Errorf("ACE type %d: private %v, want %v", typ, !want, want)
			}
		}
	})
	t.Run("dir_grant_refused", func(t *testing.T) {
		dir := t.TempDir()
		icacls(t, dir, "/grant", everyoneRead)
		if p, err := OpenPrivateDir(dir); err == nil {
			p.Close()
			t.Fatal("an Everyone-readable directory passed the policy")
		}
	})
	t.Run("key_file_grant_refused", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "id_ed25519")
		os.WriteFile(path, []byte("KEY"), 0o600)
		icacls(t, path, "/grant", everyoneRead)
		if _, err := ReadKeyFile(path); err == nil || err.Error() != "Key file is accessible to other users" {
			t.Fatalf("Everyone-readable key file = %v", err)
		}
	})
}

// aclOf is an ACL of one ACE of type typ granting sid full access.
func aclOf(typ byte, sid *syscall.SID) []byte {
	n := int(syscall.GetLengthSid(sid))
	b := make([]byte, 16+n)
	b[0] = 2 // ACL_REVISION
	binary.LittleEndian.PutUint16(b[2:], uint16(len(b)))
	binary.LittleEndian.PutUint16(b[4:], 1)
	b[8] = typ
	binary.LittleEndian.PutUint16(b[10:], uint16(8+n))
	binary.LittleEndian.PutUint32(b[12:], 0x1f01ff) // FILE_ALL_ACCESS
	copy(b[16:], unsafe.Slice((*byte)(unsafe.Pointer(sid)), n))
	return b
}

func TestPublishMoveDeadline(t *testing.T) {
	// A read-only target refuses MoveFileEx with access denied for good.
	p, dir := privateDir(t)
	writePrivate(t, p, "store", "old")
	path := filepath.Join(dir, "store")
	os.Chmod(path, 0o444)
	t.Cleanup(func() { os.Chmod(path, 0o600) })
	start := time.Now()
	var pe *PublishError
	if err := p.Publish("store", []byte("new")); !errors.As(err, &pe) || pe.Uncertain {
		t.Fatalf("Publish = %v, want a not-applied *PublishError", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Publish gave up after %v, want about 500 ms", d)
	}
}

func TestSSHServiceStubSweepLockUnreadable(t *testing.T) {
	// A lock pending deletion (classic semantics, a handle still open)
	// refuses every open with access denied: not "no lock", so kept.
	s, _, dir := stubs(t)
	lock := filepath.Join(dir, "pgservice-stub-00000000000000aa.lock")
	conf := filepath.Join(dir, "pgservice-stub-00000000000000aa-0123456789abcdef.conf")
	os.WriteFile(lock, nil, 0o600)
	os.WriteFile(conf, []byte("[x]\n"), 0o600)
	h, err := createFile(lock, deleteAccess, shareAll, nil, syscall.OPEN_EXISTING, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.CloseHandle(h)
	del := byte(1)
	if r, _, err := procSetFileInformationByHandle.Call(uintptr(h), fileDispositionInfo, uintptr(unsafe.Pointer(&del)), 1); r == 0 {
		t.Fatal(err)
	}
	s.Sweep()
	if !exists(conf) {
		t.Fatal("Sweep removed a stub whose lock it could not read")
	}
}

// SSH temps are swept only in a directory the policy accepts.
func TestSSHTempSweepAfterDirPolicy(t *testing.T) {
	dir := scratchConfigDir(t)
	os.MkdirAll(dir, 0o700)
	tmp := filepath.Join(dir, sshFileName+".tmp1")
	os.WriteFile(tmp, []byte("x"), 0o600)
	old := time.Now().Add(-time.Hour)
	os.Chtimes(tmp, old, old)
	icacls(t, dir, "/grant", "*S-1-1-0:(R)")
	Load()
	if !exists(tmp) {
		t.Fatal("swept a temp in a directory the policy refuses")
	}
}

// A directory the policy refuses refuses only a direct save's alias: the
// rest of config.json is written.
func TestDirectAliasSaveBesideRefusedSSHDir(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	d := directConn("direct.example")
	cfg.AddOrUpdate(d)
	mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
	mustSave(t, cfg)
	icacls(t, dir, "/grant", "*S-1-1-0:(R)")
	cfg = Load()
	cfg.SetProfile(d.GeneratedName(), "prod", AllowRead)
	cfg.AddOrUpdate(directConn("other.example"))
	if err := cfg.Save(); err == nil {
		t.Fatal("the alias was saved unchecked")
	}
	got := Load().direct()
	if len(got) != 2 || slices.ContainsFunc(got, func(e Connection) bool { return e.Profile != "" }) {
		t.Fatalf("direct entries %+v", got)
	}
}

// A user file's parent reached through an intermediate junction retargeted between the
// checks and the create is refused: nothing is created in either target.
func TestWriteUserFileParentSwapped(t *testing.T) {
	root := t.TempDir()
	first, second, j := filepath.Join(root, "first"), filepath.Join(root, "second"), filepath.Join(root, "j")
	os.MkdirAll(filepath.Join(first, "sub"), 0o700)
	os.MkdirAll(filepath.Join(second, "sub"), 0o700)
	linkTo(t, first, j)
	setFSStep(t, func(step, name string) error {
		if step == "open" {
			if err := os.Remove(j); err != nil {
				return err
			}
			linkTo(t, second, j)
		}
		return nil
	})
	if err := WriteUserFile(filepath.Join(j, "sub", "out.txt"), []byte("data"), false); err == nil {
		t.Error("the create followed the retargeted parent")
	}
	for _, d := range []string{filepath.Join(first, "sub"), filepath.Join(second, "sub")} {
		if entries, _ := os.ReadDir(d); len(entries) != 0 {
			t.Errorf("%s holds %d entries", d, len(entries))
		}
	}
}
