package config

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/radix29/gokit/fileutil"
)

// privateDir is a fresh private directory opened through the policy.
func privateDir(t *testing.T) (*PrivateDir, string) {
	t.Helper()
	dir := t.TempDir()
	p, err := OpenPrivateDir(dir)
	if err != nil {
		t.Fatalf("OpenPrivateDir: %v", err)
	}
	t.Cleanup(func() { p.Close() })
	return p, dir
}

// writePrivate creates name in p holding data.
func writePrivate(t *testing.T, p *PrivateDir, name, data string) {
	t.Helper()
	f, err := p.CreatePrivate(name)
	if err != nil {
		t.Fatalf("CreatePrivate(%s): %v", name, err)
	}
	if _, err := f.WriteString(data); err != nil {
		t.Fatal(err)
	}
	f.Close()
}

// readPrivate is name's content read through the policy.
func readPrivate(p *PrivateDir, name string) (string, error) {
	f, err := p.OpenPrivate(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	return string(b), err
}

// linkTo plants link to target: a symlink or, on Windows without the
// privilege (no Developer Mode), a junction, which needs none; to target's
// directory when target is a file. The policy refuses either reparse point.
func linkTo(t *testing.T, target, link string) {
	t.Helper()
	err := os.Symlink(target, link)
	if err == nil {
		return
	}
	if runtime.GOOS != "windows" {
		t.Fatal(err)
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(link), target)
	}
	if fi, err := os.Stat(target); err == nil && !fi.IsDir() {
		target = filepath.Dir(target)
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v: %s", err, out)
	}
}

// exists reports whether path names anything, a link included.
func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// mkfifoOrSkip makes a FIFO through the mkfifo tool, so this file needs no
// Unix-only syscall symbol.
func mkfifoOrSkip(t *testing.T, path string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("no FIFOs on Windows")
	}
	if out, err := exec.Command("mkfifo", "-m", "600", path).CombinedOutput(); err != nil {
		t.Skipf("mkfifo: %v: %s", err, out)
	}
	t.Cleanup(func() { os.Remove(path) })
}

// setFSStep installs fn as the fspolicy test seam for this test.
func setFSStep(t *testing.T, fn func(step, name string) error) {
	t.Helper()
	old := fsStep
	fsStep = fn
	t.Cleanup(func() { fsStep = old })
}

// helperEnv selects TestFSPolicyHelper's job in a re-executed test binary.
const helperEnv = "PGMS_FSPOLICY_HELPER"

// startHelper runs this test binary as a helper doing job in dir with arg,
// its stdout piped back.
func startHelper(t *testing.T, job, dir, arg string) (*exec.Cmd, *bufio.Reader) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestFSPolicyHelper$")
	cmd.Env = append(os.Environ(), helperEnv+"="+job, "PGMS_HELPER_DIR="+dir, "PGMS_HELPER_ARG="+arg)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	return cmd, bufio.NewReader(out)
}

// helperLine is the helper's first stdout line, or a failure naming what
// did not arrive within 5 s.
func helperLine(t *testing.T, cmd *exec.Cmd, r *bufio.Reader, missing string) string {
	t.Helper()
	got := make(chan string, 1)
	go func() {
		line, _ := r.ReadString('\n')
		got <- strings.TrimSpace(line)
	}()
	select {
	case line := <-got:
		return line
	case <-time.After(5 * time.Second):
		cmd.Process.Kill()
		t.Fatal(missing)
		return ""
	}
}

// TestFSPolicyHelper is the helper-process side of the tests above; it does
// nothing unless helperEnv selects a job.
func TestFSPolicyHelper(t *testing.T) {
	job := os.Getenv(helperEnv)
	if job == "" {
		t.Skip("helper process only")
	}
	dir, arg := os.Getenv("PGMS_HELPER_DIR"), os.Getenv("PGMS_HELPER_ARG")
	switch job {
	case "open":
		p, err := OpenPrivateDir(dir)
		if err == nil {
			_, err = p.OpenPrivate(arg)
		}
		fmt.Printf("%v\n", err)
	case "keyfile":
		_, err := ReadKeyFile(arg)
		fmt.Printf("%v\n", err)
	case "lock":
		p, err := OpenPrivateDir(dir)
		if err == nil {
			_, err = p.Lock(arg, time.Second)
		}
		fmt.Printf("locked %v\n", err)
		time.Sleep(time.Minute) // killed by the parent
	case "createkey":
		p, err := OpenPrivateDir(dir)
		var key []byte
		if err == nil {
			key, err = p.CreateKeyIfAbsent(false)
		}
		fmt.Printf("%x %v\n", key, err)
	case "legacykey":
		key, err := loadOrCreateKey(dir)
		fmt.Printf("%x %v\n", key, err)
	case "legacylock": // dir is config.json, arg how long to hold its lock
		hold, _ := time.ParseDuration(arg)
		err := fileutil.WithLock(dir, func() error {
			fmt.Println("locked")
			os.Stdout.Sync()
			time.Sleep(hold)
			return nil
		})
		fmt.Printf("released %v\n", err)
	case "sshsave", "sshop": // dir is the config home
		for _, env := range configHomeEnv {
			os.Setenv(env, dir)
		}
		cfg := Load()
		if job == "sshsave" {
			c := *sshConn()
			c.RecordID, c.Host = "", arg
			_, err := cfg.AddSSH(c, NewSecret(SecretDBPassword, []byte("pw-"+arg), true), nil)
			if err == nil {
				err = cfg.Save()
			}
			key, _ := os.ReadFile(filepath.Join(filepath.Dir(configPath()), keyFileName))
			fmt.Printf("%x %v\n", key, err)
			break
		}
		// Queue a set or clear of the first record's DB password, then
		// save once the parent creates dir/go.
		id := cfg.sshRecs[0].ID
		var err error
		if arg == "set" {
			err = cfg.SetSSHSecret(id, NewSecret(SecretDBPassword, []byte("from-helper"), true))
		} else {
			err = cfg.SetSSHSecret(id, NewSecret(SecretDBPassword, nil, false))
		}
		fmt.Printf("queued %v\n", err)
		os.Stdout.Sync()
		for !exists(filepath.Join(dir, "go")) {
			time.Sleep(10 * time.Millisecond)
		}
		fmt.Printf("saved %v\n", cfg.Save())
	}
	os.Stdout.Sync()
}

func TestPrivateFileHandleChecks(t *testing.T) {
	t.Run("private", func(t *testing.T) {
		p, _ := privateDir(t)
		writePrivate(t, p, "store", "data")
		if got, err := readPrivate(p, "store"); err != nil || got != "data" {
			t.Fatalf("read = %q, %v", got, err)
		}
	})
	t.Run("create_exclusive", func(t *testing.T) {
		p, dir := privateDir(t)
		os.WriteFile(filepath.Join(dir, "store"), []byte("old"), 0o600)
		if _, err := p.CreatePrivate("store"); !errors.Is(err, fs.ErrExist) {
			t.Fatalf("CreatePrivate over a file = %v, want fs.ErrExist", err)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, "store")); string(b) != "old" {
			t.Fatalf("existing file changed: %q", b)
		}
	})
	t.Run("created_mode", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows DACL: TestTrustStoreDACL")
		}
		p, dir := privateDir(t)
		writePrivate(t, p, "store", "x")
		if fi, _ := os.Stat(filepath.Join(dir, "store")); fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %v, want 0600", fi.Mode().Perm())
		}
	})
	t.Run("group_readable", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows DACL: TestTrustStoreDACL")
		}
		p, dir := privateDir(t)
		writePrivate(t, p, "store", "x")
		os.Chmod(filepath.Join(dir, "store"), 0o640)
		if _, err := readPrivate(p, "store"); err == nil || !strings.Contains(err.Error(), "accessible to other users") {
			t.Fatalf("group-readable store = %v", err)
		}
	})
	t.Run("dir_not_private", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows DACL: TestTrustStoreDACL")
		}
		dir := t.TempDir()
		os.Chmod(dir, 0o755)
		if p, err := OpenPrivateDir(dir); err == nil {
			p.Close()
			t.Fatal("a 0755 directory passed the policy")
		}
	})
	t.Run("hard_link", func(t *testing.T) {
		p, dir := privateDir(t)
		writePrivate(t, p, "store", "x")
		if err := os.Link(filepath.Join(dir, "store"), filepath.Join(dir, "other")); err != nil {
			t.Fatal(err)
		}
		if _, err := readPrivate(p, "store"); err == nil || !strings.Contains(err.Error(), "unexpected hard links (2)") {
			t.Fatalf("two-link store = %v", err)
		}
	})
	t.Run("symlink", func(t *testing.T) {
		p, dir := privateDir(t)
		writePrivate(t, p, "target", "x")
		linkTo(t, "target", filepath.Join(dir, "store"))
		if _, err := readPrivate(p, "store"); err == nil || !strings.Contains(err.Error(), "is a link") {
			t.Fatalf("a link read = %v, want an is-a-link refusal", err)
		}
	})
	t.Run("directory", func(t *testing.T) {
		p, dir := privateDir(t)
		os.Mkdir(filepath.Join(dir, "store"), 0o700)
		if _, err := readPrivate(p, "store"); err == nil {
			t.Fatal("a directory opened as the store")
		}
	})
	t.Run("publish_target_open", func(t *testing.T) {
		p, _ := privateDir(t)
		writePrivate(t, p, "store", "old")
		f, err := p.OpenPrivate("store")
		if err != nil {
			t.Fatal(err)
		}
		go func() { time.Sleep(50 * time.Millisecond); f.Close() }()
		if err := p.Publish("store", []byte("new")); err != nil {
			t.Fatalf("Publish over a briefly held target: %v", err)
		}
		if got, err := readPrivate(p, "store"); err != nil || got != "new" {
			t.Fatalf("read = %q, %v", got, err)
		}
	})
	t.Run("fifo", func(t *testing.T) {
		_, dir := privateDir(t)
		mkfifoOrSkip(t, filepath.Join(dir, "store"))
		cmd, r := startHelper(t, "open", dir, "store")
		line := helperLine(t, cmd, r, "FIFO open blocked: O_NONBLOCK missing")
		if !strings.Contains(line, "not a regular file") {
			t.Fatalf("FIFO open = %q, want a not-a-regular-file refusal", line)
		}
	})
}

func TestPrivateFileLeafSwapAfterCheck(t *testing.T) {
	// B has A's owner and mode: only the file identity tells them apart.
	for _, step := range []string{"open", "opened"} {
		t.Run(step, func(t *testing.T) {
			p, dir := privateDir(t)
			writePrivate(t, p, "store", "A")
			writePrivate(t, p, "b", "B")
			// Moved aside first: Windows cannot replace a file held open.
			setFSStep(t, func(s, name string) error {
				if s == step && name == "store" {
					if err := os.Rename(filepath.Join(dir, "store"), filepath.Join(dir, "aside")); err != nil {
						return err
					}
					return os.Rename(filepath.Join(dir, "b"), filepath.Join(dir, "store"))
				}
				return nil
			})
			got, err := readPrivate(p, "store")
			if err == nil || !strings.Contains(err.Error(), "changed while opening") {
				t.Fatalf("swapped store read %q, %v; want a refusal", got, err)
			}
		})
	}
	// A link swapped in after the pre-open check: the leaf open itself must
	// not follow it. On Windows the link is an AF_UNIX socket, a file
	// reparse point any user may create; a junction is a directory, which
	// the leaf open refuses with or without following it.
	t.Run("open_link", func(t *testing.T) {
		p, dir := privateDir(t)
		writePrivate(t, p, "store", "A")
		writePrivate(t, p, "target", "B")
		t.Chdir(dir) // a socket path is short
		setFSStep(t, func(s, name string) error {
			if s == "open" && name == "store" {
				os.Rename("store", "aside")
				if runtime.GOOS != "windows" {
					linkTo(t, "target", "store")
				} else if l, err := net.Listen("unix", "store"); err != nil {
					t.Fatal(err)
				} else {
					t.Cleanup(func() { l.Close() })
				}
			}
			return nil
		})
		if got, err := readPrivate(p, "store"); err == nil || !strings.Contains(err.Error(), "is a link") {
			t.Fatalf("a link swapped in read %q, %v; want an is-a-link refusal", got, err)
		}
	})
}

func TestPrivateFileIntermediateLink(t *testing.T) {
	t.Run("dir_link", func(t *testing.T) {
		real := t.TempDir()
		link := filepath.Join(t.TempDir(), "cfg")
		linkTo(t, real, link)
		if p, err := OpenPrivateDir(link); err == nil {
			p.Close()
			t.Fatal("a linked config directory passed the policy")
		}
	})
	t.Run("dir_swapped_after_open", func(t *testing.T) {
		parent := t.TempDir()
		dir := filepath.Join(parent, "cfg")
		os.Mkdir(dir, 0o700)
		p, err := OpenPrivateDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer p.Close()
		if err := os.Rename(dir, filepath.Join(parent, "moved")); err != nil {
			return // Windows: the retained handle forbids it
		}
		other := t.TempDir()
		os.WriteFile(filepath.Join(other, "store"), []byte("planted"), 0o600)
		linkTo(t, other, dir)
		if got, err := readPrivate(p, "store"); err == nil {
			t.Fatalf("read %q through a swapped directory", got)
		}
	})
	t.Run("leaf_link", func(t *testing.T) {
		p, dir := privateDir(t)
		outside := filepath.Join(t.TempDir(), "outside")
		os.WriteFile(outside, []byte("x"), 0o600)
		linkTo(t, outside, filepath.Join(dir, "store"))
		if _, err := readPrivate(p, "store"); err == nil || !strings.Contains(err.Error(), "is a link") {
			t.Fatalf("a link out of the directory read = %v, want an is-a-link refusal", err)
		}
	})
}

// publishStep is one call of the fspolicy seam during a publish.
type publishStep struct {
	step, name string
	failed     bool
}

// durableAt reports whether a crash just before log[k] keeps name's last
// rename: a later barrier (directory sync, after Windows' write-through
// rename too) must have run.
func durableAt(log []publishStep, k int, name string) bool {
	renamed := false
	for _, s := range log[:k] {
		if s.failed {
			continue
		}
		if s.step == "rename" && s.name == name {
			renamed = true
		}
		if renamed && s.step == "dirsync" {
			return true
		}
	}
	return false
}

func TestDurablePublishFailureAtEachStep(t *testing.T) {
	t.Run("config", func(t *testing.T) {
		steps := []string{"create", "write", "sync", "rename", "renamed", "dirsync"}
		for _, target := range []string{"store", "marker"} {
			for _, step := range steps {
				t.Run(target+"_"+step, func(t *testing.T) {
					p, dir := privateDir(t)
					writePrivate(t, p, "store", "old")
					var log []publishStep
					setFSStep(t, func(s, name string) error {
						fail := s == step && name == target
						log = append(log, publishStep{s, name, fail})
						if fail {
							return errors.New("injected")
						}
						return nil
					})
					err := p.PublishPair("store", []byte("new"), "marker", []byte("m"))
					setFSStep(t, func(string, string) error { return nil })
					var pe *PublishError
					if !errors.As(err, &pe) {
						t.Fatalf("PublishPair = %v, want *PublishError", err)
					}
					postRename := step == "renamed" || step == "dirsync"
					if pe.Uncertain != postRename {
						t.Fatalf("Uncertain = %v, want %v", pe.Uncertain, postRename)
					}
					store, _ := readPrivate(p, "store")
					marker := exists(filepath.Join(dir, "marker"))
					switch {
					case target == "store" && !postRename:
						if store != "old" || marker {
							t.Fatalf("not applied: store %q, marker present %v", store, marker)
						}
					case target == "store":
						if store != "new" || marker {
							t.Fatalf("uncertain store: store %q, marker present %v", store, marker)
						}
					default:
						if store != "new" || marker != postRename {
							t.Fatalf("marker fault: store %q, marker present %v", store, marker)
						}
					}
					for k := range len(log) + 1 {
						if durableAt(log, k, "marker") && !durableAt(log, k, "store") {
							t.Fatalf("crash before step %d keeps the marker without the store: %v", k, log)
						}
					}
					entries, _ := os.ReadDir(dir)
					for _, e := range entries {
						if strings.Contains(e.Name(), ".tmp") {
							t.Fatalf("temp left behind: %s", e.Name())
						}
					}
				})
			}
		}
		// The target changed by someone else at the failed rename: pgMS
		// cannot tell what is in place.
		for _, change := range []string{"removed", "replaced"} {
			t.Run("store_rename_target_"+change, func(t *testing.T) {
				p, dir := privateDir(t)
				writePrivate(t, p, "store", "old")
				setFSStep(t, func(s, name string) error {
					if s == "rename" && name == "store" {
						os.Remove(filepath.Join(dir, "store"))
						if change == "replaced" {
							os.WriteFile(filepath.Join(dir, "store"), []byte("third"), 0o600)
						}
						return errors.New("injected")
					}
					return nil
				})
				var pe *PublishError
				if err := p.Publish("store", []byte("new")); !errors.As(err, &pe) || !pe.Uncertain {
					t.Fatalf("Publish = %v, want an uncertain *PublishError", err)
				}
				if names := dirNames(dir); slices.ContainsFunc(names, func(n string) bool { return strings.Contains(n, ".tmp") }) {
					t.Fatalf("temp left behind: %v", names)
				}
			})
		}
		t.Run("store_temp_swapped", func(t *testing.T) {
			p, dir := privateDir(t)
			writePrivate(t, p, "store", "old")
			var planted string
			setFSStep(t, func(s, name string) error {
				if s == "rename" && name == "store" {
					for _, n := range dirNames(dir) {
						if strings.HasPrefix(n, "store.tmp") {
							os.Rename(filepath.Join(dir, n), filepath.Join(dir, "aside"))
							writePrivate(t, p, n, "planted")
							planted = n
						}
					}
				}
				return nil
			})
			var pe *PublishError
			if err := p.Publish("store", []byte("new")); !errors.As(err, &pe) || pe.Uncertain {
				t.Fatalf("Publish = %v, want a not-applied *PublishError", err)
			}
			if got, _ := readPrivate(p, "store"); got != "old" {
				t.Fatalf("store %q, want old", got)
			}
			if got, _ := readPrivate(p, planted); got != "planted" {
				t.Fatalf("the planted temp was removed: %v", dirNames(dir))
			}
		})
		t.Run("store_temp_opened", func(t *testing.T) {
			p, dir := privateDir(t)
			writePrivate(t, p, "store", "old")
			setFSStep(t, func(s, name string) error {
				if s == "opened" && strings.HasPrefix(name, "store.tmp") {
					return errors.New("injected")
				}
				return nil
			})
			var pe *PublishError
			if err := p.Publish("store", []byte("new")); !errors.As(err, &pe) || pe.Uncertain {
				t.Fatalf("Publish = %v, want a not-applied *PublishError", err)
			}
			if names := dirNames(dir); !slices.Equal(names, []string{"store"}) {
				t.Fatalf("directory holds %v, want the store alone", names)
			}
		})
	})
}

func TestSSHFileLockNoExpiry(t *testing.T) {
	p, dir := privateDir(t)
	cmd, r := startHelper(t, "lock", dir, "ssh.lock")
	if line := helperLine(t, cmd, r, "helper never took the lock"); line != "locked <nil>" {
		t.Fatalf("helper: %q", line)
	}
	// Far older than gokit's 10 s staleness: an OS lock does not care.
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(dir, "ssh.lock"), old, old)
	if f, err := p.Lock("ssh.lock", 200*time.Millisecond); !errors.Is(err, ErrLockBusy) {
		if f != nil {
			f.Close()
		}
		t.Fatalf("Lock under a live holder = %v, want ErrLockBusy", err)
	}
	// The holder dies while Lock waits: the wait ends in the lock.
	go func() { time.Sleep(200 * time.Millisecond); cmd.Process.Kill() }()
	f, err := p.Lock("ssh.lock", 5*time.Second)
	if err != nil {
		t.Fatalf("Lock while the holder died: %v", err)
	}
	f.Close()
	if !exists(filepath.Join(dir, "ssh.lock")) {
		t.Fatal("lock file removed")
	}

	// An alias commit only tries the SSH file's lock: under a live holder of
	// an hour-old lock it gives up busy, removing nothing.
	cmd, r = startHelper(t, "lock", dir, sshLockName)
	if line := helperLine(t, cmd, r, "helper never took the SSH file lock"); line != "locked <nil>" {
		t.Fatalf("helper: %q", line)
	}
	os.Chtimes(filepath.Join(dir, sshLockName), old, old)
	setAliasDeadline(t, 300*time.Millisecond)
	j := &SaveJob{path: filepath.Join(dir, "config.json"), sshOps: []sshOp{{kind: opProfile, id: "x", alias: "a"}}}
	if err := j.runSSH(dir); !errors.Is(err, ErrSettingsBusy) {
		t.Fatalf("alias commit under a live holder = %v, want ErrSettingsBusy", err)
	}
	if !exists(filepath.Join(dir, sshLockName)) || exists(filepath.Join(dir, "config.json.lock")) {
		t.Fatalf("directory holds %v: want the SSH lock kept, the legacy lock released", dirNames(dir))
	}
}

// pathPrims opens a key directory whose lookups fail with a PolicyError
// naming a path, as darwinDir.same's does.
type pathPrims struct{}

type pathDir struct{ fsDir }

func (pathPrims) openDir(string) (fsDir, error) { return pathDir{}, nil }
func (pathDir) facts() fileFacts                { return fileFacts{dir: true} }
func (pathDir) close() error                    { return nil }
func (pathDir) lstat(string) (fileFacts, error) {
	return fileFacts{}, &PolicyError{"/secret/keys", "changed while opening"}
}

func TestExternalKeyReadChecks(t *testing.T) {
	// checkRefused asserts a refusal naming the field, never the path.
	checkRefused := func(t *testing.T, path string, err error) {
		t.Helper()
		if err == nil {
			t.Fatal("key file read")
		}
		if !strings.HasPrefix(err.Error(), "Key file ") || strings.Contains(err.Error(), filepath.Dir(path)) {
			t.Fatalf("error %q: want the Key file field and no path", err)
		}
	}
	keyIn := func(t *testing.T) (string, string) {
		dir := t.TempDir()
		path := filepath.Join(dir, "id_ed25519")
		os.WriteFile(path, []byte("KEY"), 0o600)
		return dir, path
	}
	t.Run("ok", func(t *testing.T) {
		_, path := keyIn(t)
		if b, err := ReadKeyFile(path); err != nil || string(b) != "KEY" {
			t.Fatalf("ReadKeyFile = %q, %v", b, err)
		}
	})
	t.Run("hard_link_allowed", func(t *testing.T) {
		dir, path := keyIn(t)
		os.Link(path, filepath.Join(dir, "copy"))
		if _, err := ReadKeyFile(path); err != nil {
			t.Fatalf("a hard-linked key refused: %v", err)
		}
	})
	// wantText asserts the exact refusal, which names the field, not the path.
	wantText := func(t *testing.T, err error, want string) {
		t.Helper()
		if err == nil || err.Error() != want {
			t.Fatalf("ReadKeyFile = %v, want %q", err, want)
		}
	}
	t.Run("missing", func(t *testing.T) {
		_, err := ReadKeyFile(filepath.Join(t.TempDir(), "none"))
		wantText(t, err, "Key file does not exist")
	})
	t.Run("too_large", func(t *testing.T) {
		_, path := keyIn(t)
		os.WriteFile(path, make([]byte, maxKeyFile+1), 0o600)
		_, err := ReadKeyFile(path)
		wantText(t, err, "Key file is too large")
	})
	t.Run("inner_path", func(t *testing.T) {
		old := prims
		prims = pathPrims{}
		t.Cleanup(func() { prims = old })
		_, err := ReadKeyFile(keyPath("id_ed25519"))
		wantText(t, err, "Key file changed while opening")
	})
	t.Run("directory", func(t *testing.T) {
		path := t.TempDir()
		_, err := ReadKeyFile(path)
		checkRefused(t, path, err)
	})
	t.Run("symlink", func(t *testing.T) {
		dir, path := keyIn(t)
		link := filepath.Join(dir, "link")
		linkTo(t, path, link)
		_, err := ReadKeyFile(link)
		wantText(t, err, "Key file is a link")
	})
	t.Run("parent_link", func(t *testing.T) {
		dir, _ := keyIn(t)
		link := filepath.Join(t.TempDir(), "keys")
		linkTo(t, dir, link)
		path := filepath.Join(link, "id_ed25519")
		if _, err := ReadKeyFile(path); err == nil || err.Error() != "Key file is under a link" {
			t.Fatalf("key under a linked directory = %v", err)
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		_, path := keyIn(t)
		if runtime.GOOS == "windows" {
			if out, err := exec.Command("icacls", path, "/deny", "*S-1-1-0:(RD)").CombinedOutput(); err != nil {
				t.Fatalf("icacls: %v: %s", err, out)
			}
		} else {
			if os.Geteuid() == 0 {
				t.Skip("root reads a mode-0 file")
			}
			os.Chmod(path, 0)
		}
		_, err := ReadKeyFile(path)
		wantText(t, err, "Key file cannot be read")
	})
	t.Run("group_readable", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows DACL: TestTrustStoreDACL")
		}
		_, path := keyIn(t)
		os.Chmod(path, 0o640)
		_, err := ReadKeyFile(path)
		checkRefused(t, path, err)
	})
	t.Run("fifo", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "id_ed25519")
		mkfifoOrSkip(t, path)
		cmd, r := startHelper(t, "keyfile", "", path)
		line := helperLine(t, cmd, r, "FIFO open blocked: O_NONBLOCK missing")
		if line != "Key file is not a regular file" {
			t.Fatalf("FIFO key = %q", line)
		}
	})
}

// legacyLinkedKey leaves dir as an interrupted gokit CreateAtomic (or pgMS's
// own Unix creator killed between link and unlink) does: pgms.key and a
// pgms.key.tmp<digits> sibling naming the same file.
func legacyLinkedKey(t *testing.T, dir string) []byte {
	t.Helper()
	key := bytes.Repeat([]byte{7}, 32)
	tmp := filepath.Join(dir, keyFileName+".tmp1234567")
	if err := os.WriteFile(tmp, key, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(tmp, filepath.Join(dir, keyFileName)); err != nil {
		t.Fatal(err)
	}
	return key
}

// dirNames is dir's entries.
func dirNames(dir string) []string {
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestKeyLinkCrashRecovery(t *testing.T) {
	t.Run("config", func(t *testing.T) {
		p, dir := privateDir(t)
		key := legacyLinkedKey(t, dir)
		before, _ := os.Stat(filepath.Join(dir, keyFileName))
		got, err := p.ReadKey()
		if err != nil || !bytes.Equal(got, key) {
			t.Fatalf("ReadKey = %x, %v", got, err)
		}
		after, err := os.Stat(filepath.Join(dir, keyFileName))
		if err != nil || !os.SameFile(before, after) {
			t.Fatalf("pgms.key replaced: %v", err)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, keyFileName)); !bytes.Equal(b, key) {
			t.Fatal("key bytes changed")
		}
		if names := dirNames(dir); !slices.Equal(names, []string{keyFileName}) {
			t.Fatalf("directory holds %v, want pgms.key alone", names)
		}
	})
	t.Run("reopen_swapped", func(t *testing.T) {
		p, dir := privateDir(t)
		legacyLinkedKey(t, dir)
		writePrivate(t, p, "other", strings.Repeat("o", 32))
		opens := 0
		setFSStep(t, func(s, name string) error {
			if s == "opened" && name == keyFileName {
				if opens++; opens == 2 {
					os.Rename(filepath.Join(dir, keyFileName), filepath.Join(dir, "aside"))
					os.Rename(filepath.Join(dir, "other"), filepath.Join(dir, keyFileName))
				}
			}
			return nil
		})
		if key, err := p.ReadKey(); err == nil || !strings.Contains(err.Error(), "changed while opening") {
			t.Fatalf("ReadKey of a key swapped at the reopen = %x, %v", key, err)
		}
	})
}

func TestKeyUnexpectedLinksFailClosed(t *testing.T) {
	cases := []struct {
		name  string
		plant func(t *testing.T, dir string)
		links int
	}{
		{"no_matching_temp", func(t *testing.T, dir string) {
			os.Link(filepath.Join(dir, keyFileName), filepath.Join(dir, "backup"))
		}, 2},
		{"temp_other_identity", func(t *testing.T, dir string) {
			os.Link(filepath.Join(dir, keyFileName), filepath.Join(dir, "backup"))
			os.WriteFile(filepath.Join(dir, keyFileName+".tmp42"), bytes.Repeat([]byte{7}, 32), 0o600)
		}, 2},
		{"reparse_temp", func(t *testing.T, dir string) {
			os.Link(filepath.Join(dir, keyFileName), filepath.Join(dir, "backup"))
			linkTo(t, keyFileName, filepath.Join(dir, keyFileName+".tmp42"))
		}, 2},
		{"three_links", func(t *testing.T, dir string) {
			os.Link(filepath.Join(dir, keyFileName), filepath.Join(dir, keyFileName+".tmp1"))
			os.Link(filepath.Join(dir, keyFileName), filepath.Join(dir, keyFileName+".tmp2"))
		}, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, dir := privateDir(t)
			key := bytes.Repeat([]byte{7}, 32)
			writePrivate(t, p, keyFileName, string(key))
			tc.plant(t, dir)
			want := dirNames(dir)
			_, err := p.ReadKey()
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("has unexpected hard links (%d); remove the extra links", tc.links)) ||
				!strings.Contains(err.Error(), keyFileName) {
				t.Fatalf("ReadKey = %v, want the unexpected-links refusal naming the file", err)
			}
			if got := dirNames(dir); !slices.Equal(got, want) {
				t.Fatalf("directory changed: %v, was %v", got, want)
			}
			if b, _ := os.ReadFile(filepath.Join(dir, keyFileName)); !bytes.Equal(b, key) {
				t.Fatal("key bytes changed")
			}
		})
	}
}

func TestFSPrimsPlatformAllowlist(t *testing.T) {
	old := sshGOOS
	t.Cleanup(func() { sshGOOS = old })
	dir := t.TempDir()
	for _, goos := range []string{"android", "ios", "freebsd", "openbsd", "netbsd", "illumos", "plan9"} {
		sshGOOS = goos
		if _, err := OpenPrivateDir(dir); !errors.Is(err, ErrSSHPlatformUnsupported) {
			t.Errorf("GOOS %s: OpenPrivateDir = %v, want ErrSSHPlatformUnsupported", goos, err)
		}
		if _, err := ReadKeyFile(filepath.Join(dir, "k")); !errors.Is(err, ErrSSHPlatformUnsupported) {
			t.Errorf("GOOS %s: ReadKeyFile = %v, want ErrSSHPlatformUnsupported", goos, err)
		}
	}
	sshGOOS = runtime.GOOS
	p, err := OpenPrivateDir(dir)
	if err != nil {
		t.Fatalf("GOOS %s: %v", runtime.GOOS, err)
	}
	p.Close()
	for _, goos := range []string{"linux", "darwin", "windows"} {
		if err := checkSSHPlatform(goos); err != nil {
			t.Errorf("checkSSHPlatform(%s) = %v", goos, err)
		}
	}
}

// A confirmed overwrite whose name reappears before the create fails:
// nothing is written over it.
func TestWriteUserFileNameSwap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "swap.txt")
	os.WriteFile(path, []byte("old"), 0o600)
	setFSStep(t, func(step, name string) error {
		if step == "removed" {
			return os.WriteFile(path, []byte("intruder"), 0o600)
		}
		return nil
	})
	if err := WriteUserFile(path, []byte("new"), true); !errors.Is(err, errFileChanged) {
		t.Fatalf("err = %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != "intruder" {
		t.Errorf("file %q", b)
	}
}

// A confirmed overwrite whose file is swapped between its check and its
// remove refuses: the swapped-in file survives.
func TestWriteUserFileRemoveChecksIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "swap.txt")
	os.WriteFile(path, []byte("old"), 0o600)
	setFSStep(t, func(step, name string) error {
		if step == "remove" {
			os.Remove(path)
			return os.WriteFile(path, []byte("intruder"), 0o600)
		}
		return nil
	})
	var pe *PolicyError
	if err := WriteUserFile(path, []byte("new"), true); !errors.As(err, &pe) || pe.Rule != ruleChanged {
		t.Fatalf("err = %v, want the file changed", err)
	}
	if b, _ := os.ReadFile(path); string(b) != "intruder" {
		t.Errorf("file %q", b)
	}
}

// factsPrims opens real directories that report f as their own facts.
type factsPrims struct{ f fileFacts }

type factsDir struct {
	fsDir
	f fileFacts
}

func (p factsPrims) openDir(path string) (fsDir, error) {
	d, err := realPrims.openDir(path)
	if err != nil {
		return nil, err
	}
	return factsDir{d, p.f}, nil
}
func (d factsDir) facts() fileFacts { return d.f }

// realPrims is the platform's prims, for wrappers.
var realPrims = prims

// A parent that turns out a link or not a directory once opened refuses
// the write.
func TestWriteUserFileParentRevalidated(t *testing.T) {
	for _, f := range []fileFacts{{link: true, dir: true}, {}} {
		dir := t.TempDir()
		path := filepath.Join(dir, "out.txt")
		old := prims
		prims = factsPrims{f}
		err := WriteUserFile(path, []byte("data"), false)
		prims = old
		var pe *PolicyError
		if !errors.As(err, &pe) || pe.Rule != "is under a link" {
			t.Errorf("%+v: err = %v", f, err)
		}
		if exists(path) {
			t.Errorf("%+v: file written", f)
		}
	}
}

// A failed write or sync removes the file it created.
func TestWriteUserFileFailureRemovesPartial(t *testing.T) {
	for _, step := range []string{"write", "sync"} {
		dir := t.TempDir()
		setFSStep(t, func(s, name string) error {
			if s == step {
				return errors.New("injected")
			}
			return nil
		})
		if err := WriteUserFile(filepath.Join(dir, "out.txt"), []byte("data"), false); err == nil {
			t.Errorf("%s: no error", step)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Errorf("%s: %d entries left", step, len(entries))
		}
	}
	// The cleanup removes only the file it created: one swapped in survives.
	dir := t.TempDir()
	path := filepath.Join(dir, "out.txt")
	setFSStep(t, func(s, name string) error {
		if s == "sync" {
			os.Rename(path, filepath.Join(dir, "aside"))
			os.WriteFile(path, []byte("intruder"), 0o600)
			return errors.New("injected")
		}
		return nil
	})
	if err := WriteUserFile(path, []byte("data"), false); err == nil {
		t.Error("swapped: no error")
	}
	if b, _ := os.ReadFile(path); string(b) != "intruder" {
		t.Errorf("swapped: file %q", b)
	}
}
