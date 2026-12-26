package db

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/radix29/pgms/internal/config"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// newTestTrust is a trust store in a fresh directory: the pgMS store in
// root/pgms, the user file root/ssh/known_hosts, no system file.
func newTestTrust(t *testing.T) *trustStore {
	t.Helper()
	return trustStoreIn(t.TempDir())
}

func trustStoreIn(root string) *trustStore {
	os.MkdirAll(filepath.Join(root, "ssh"), 0o700)
	return newTrustStoreAt(filepath.Join(root, "pgms"), filepath.Join(root, "ssh", "known_hosts"), filepath.Join(root, "ssh_known_hosts"))
}

func writeUserFile(t *testing.T, ts *trustStore, data string) {
	t.Helper()
	if err := os.WriteFile(ts.userPath, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeStore publishes name in the pgMS directory as another pgMS (or
// ssh-keygen) would.
func writeStore(t *testing.T, ts *trustStore, name, data string) {
	t.Helper()
	p, err := config.OpenPrivateDir(ts.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if err := p.Publish(name, []byte(data)); err != nil {
		t.Fatal(err)
	}
}

func readStore(t *testing.T, ts *trustStore, name string) (string, bool) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(ts.dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b), true
}

// decideNow is a connect's decision for key at host:port.
func decideNow(t *testing.T, ts *trustStore, host string, port int, key ssh.PublicKey) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	snap, err := ts.evaluate(ctx)
	if err != nil {
		return err
	}
	return snap.decide(endpointDial(host, port), key)
}

var errFault = errors.New("injected fault")

// fsFaults wraps a trust store's file operations: it logs each successful
// publish and barrier, injects a fault at a step ("publish known_hosts",
// "barrier known_hosts", …) and models a crash, keeping per name only what
// a successful publish or barrier made durable.
type fsFaults struct {
	dir     string
	mu      sync.Mutex
	log     []string
	faults  map[string]string // step → fail, uncertain or crash
	durable map[string][]byte // nil value: durably absent
}

// errCrash is the process dying at a step: the write is applied, not durable.
var errCrash = errors.New("crashed")

func injectFaults(t *testing.T, ts *trustStore) *fsFaults {
	f := &fsFaults{dir: ts.dir, faults: map[string]string{}, durable: map[string][]byte{}}
	for _, name := range []string{trustStoreName, trustMarkerName} {
		b, _ := os.ReadFile(filepath.Join(ts.dir, name))
		f.durable[name] = b
	}
	open := ts.openDir
	ts.openDir = func(dir string) (trustFS, error) {
		d, err := open(dir)
		if err != nil {
			return nil, err
		}
		return &faultDir{d, f}, nil
	}
	return f
}

func (f *fsFaults) set(step, mode string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.faults[step] = mode
}

func (f *fsFaults) take(step string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.faults[step]
	delete(f.faults, step)
	return m
}

func (f *fsFaults) done(step, name string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, step)
	f.durable[name] = data
}

func (f *fsFaults) steps() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.log
	f.log = nil
	return s
}

// crash leaves on disk only what was made durable.
func (f *fsFaults) crash(t *testing.T) {
	t.Helper()
	for name, b := range f.durable {
		path := filepath.Join(f.dir, name)
		if b == nil {
			os.Remove(path)
		} else if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

type faultDir struct {
	trustFS
	f *fsFaults
}

func (d *faultDir) Publish(name string, data []byte) error {
	step := "publish " + name
	switch d.f.take(step) {
	case "fail":
		return &config.PublishError{Name: name, Err: errFault}
	case "uncertain":
		if err := d.trustFS.Publish(name, data); err != nil {
			return err
		}
		return &config.PublishError{Name: name, Uncertain: true, Err: errFault}
	case "crash":
		if err := d.trustFS.Publish(name, data); err != nil {
			return err
		}
		return errCrash
	}
	err := d.trustFS.Publish(name, data)
	if err == nil {
		d.f.done(step, name, data)
	}
	return err
}

func (d *faultDir) Sync(f *os.File, name string) error {
	step := "barrier " + name
	if m := d.f.take(step); m != "" {
		f.Close()
		return errFault
	}
	err := d.trustFS.Sync(f, name)
	if err == nil {
		b, _ := os.ReadFile(filepath.Join(d.f.dir, name))
		d.f.done(step, name, b)
	}
	return err
}

// checkMarkerOrder fails if a marker publish in steps is not preceded by a
// durable store (a store publish or barrier) in the same flow.
func checkMarkerOrder(t *testing.T, steps []string) {
	t.Helper()
	durable := false
	for _, s := range steps {
		switch s {
		case "publish " + trustStoreName, "barrier " + trustStoreName:
			durable = true
		case "publish " + trustMarkerName:
			if !durable {
				t.Errorf("marker before a durable store: %v", steps)
			}
		}
	}
}

func TestTrustStoreStrictParse(t *testing.T) {
	key := testKey(t)
	t.Run("pgms_store_patterns", func(t *testing.T) {
		for name, hosts := range map[string]string{
			"star":     "*.example",
			"question": "db?.example",
			"negation": "db.example,!other.example",
		} {
			t.Run(name, func(t *testing.T) {
				ts := newTestTrust(t)
				writeStore(t, ts, trustStoreName, pinLine("db.example", key)+"\n"+hosts+" "+keyText(key)+"\n")
				writeStore(t, ts, trustMarkerName, "")
				for _, host := range []string{"db.example", "other.example"} {
					se := storeFailure(t, decideNow(t, ts, host, 22, key))
					if se.Store != storePGMS || se.StoreLine != 2 || se.StorePath != filepath.Join(ts.dir, trustStoreName) {
						t.Errorf("%s: store %s %s:%d, want the pgMS store line 2", host, se.Store, se.StorePath, se.StoreLine)
					}
				}
				ts2 := newTestTrust(t)
				writeUserFile(t, ts2, hosts+" "+keyText(key)+"\n")
				if err := decideNow(t, ts2, "db1.example", 22, key); reasonOf(err) == ReasonTrustStore {
					t.Errorf("the user file may use %q: %v", hosts, err)
				}
			})
		}
	})
	t.Run("malformed_line", func(t *testing.T) {
		ts := newTestTrust(t)
		writeStore(t, ts, trustStoreName, "# pins\n"+pinLine("db.example", key)+"\nnot a known_hosts line\n")
		writeStore(t, ts, trustMarkerName, "")
		if se := storeFailure(t, decideNow(t, ts, "db.example", 22, key)); se.StoreLine != 3 {
			t.Errorf("line %d, want 3", se.StoreLine)
		}
	})
	t.Run("empty_store_valid", func(t *testing.T) {
		ts := newTestTrust(t)
		writeStore(t, ts, trustStoreName, "")
		writeStore(t, ts, trustMarkerName, "")
		if err := decideNow(t, ts, "db.example", 22, key); reasonOf(err) != ReasonHostUnknown {
			t.Errorf("empty store: %v, want unknown", err)
		}
	})
}

func TestUnreadableStoreRefusesAll(t *testing.T) {
	key, other := testKey(t), testKey(t)
	for name, setup := range map[string]func(t *testing.T, ts *trustStore){
		"pgms_store_directory": func(t *testing.T, ts *trustStore) {
			os.MkdirAll(filepath.Join(ts.dir, trustStoreName), 0o700)
			writeStore(t, ts, trustMarkerName, "")
			writeUserFile(t, ts, "matched.example "+keyText(key)+"\n")
		},
		"pgms_store_malformed": func(t *testing.T, ts *trustStore) {
			writeStore(t, ts, trustStoreName, "garbage\n")
			writeStore(t, ts, trustMarkerName, "")
			writeUserFile(t, ts, "matched.example "+keyText(key)+"\n")
		},
		"user_file_unsafe": func(t *testing.T, ts *trustStore) {
			writeUserFile(t, ts, "matched.example "+keyText(key)+"\n")
			if runtime.GOOS == "windows" {
				if out, err := exec.Command("icacls", ts.userPath, "/grant", "*S-1-1-0:(W)").CombinedOutput(); err != nil {
					t.Fatalf("icacls: %v: %s", err, out)
				}
			} else {
				os.Chmod(ts.userPath, 0o666)
			}
		},
		"user_file_directory": func(t *testing.T, ts *trustStore) {
			os.MkdirAll(ts.userPath, 0o700)
			if _, err := ts.commitPin(context.Background(), "matched.example", 22, key); reasonOf(err) != ReasonTrustStore {
				t.Errorf("commitPin with an unreadable user file: %v, want %s", err, ReasonTrustStore)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			ts := newTestTrust(t)
			setup(t, ts)
			for _, c := range []struct {
				host string
				key  ssh.PublicKey
			}{{"matched.example", key}, {"matched.example", other}, {"unknown.example", key}} {
				storeFailure(t, decideNow(t, ts, c.host, 22, c.key))
			}
		})
	}
}

func TestTrustEvaluationCombination(t *testing.T) {
	key, other := testKey(t), testKey(t)
	pin := func(k ssh.PublicKey) string { return pinLine("db.example", k) + "\n" }
	plain := func(k ssh.PublicKey) string { return "db.example " + keyText(k) + "\n" }
	revoked := "@revoked * " + keyText(key) + "\n"
	for _, c := range []struct {
		name, pgms, user, reason, store string
	}{
		{"match_pgms", pin(key), "", "", ""},
		{"match_user", "", plain(key), "", ""},
		{"match_both", pin(key), plain(key), "", ""},
		{"unknown_all", pin(other)[:0], "elsewhere " + keyText(key) + "\n", ReasonHostUnknown, ""},
		{"mismatch_user_over_pgms_match", pin(key), plain(other), ReasonHostKeyMismatch, storeUser},
		{"mismatch_pgms_over_user_match", pin(other), plain(key), ReasonHostKeyMismatch, storePGMS},
		{"revoked_over_match", pin(key), revoked, ReasonHostKeyRevoked, storeUser},
		{"revoked_over_error", "garbage\n", revoked, ReasonHostKeyRevoked, storeUser},
		{"error_over_match", "garbage\n", plain(key), ReasonTrustStore, storePGMS},
		{"error_over_mismatch", pin(other), "garbage\n", ReasonTrustStore, storeUser},
		{"ca_as_raw", "", "@cert-authority db.example " + keyText(key) + "\n", ReasonHostKeyMismatch, storeUser},
		{"ca_not_a_pin", "", "@cert-authority db.example " + keyText(other) + "\n", ReasonHostUnknown, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			ts := newTestTrust(t)
			if c.pgms != "" {
				writeStore(t, ts, trustStoreName, c.pgms)
				writeStore(t, ts, trustMarkerName, "")
			}
			writeUserFile(t, ts, c.user)
			err := decideNow(t, ts, "db.example", 22, key)
			if reasonOf(err) != c.reason || c.reason == "" && err != nil {
				t.Fatalf("decision %v, want %q", err, c.reason)
			}
			if se, ok := errors.AsType[*SSHError](err); ok && c.store != "" && se.Store != c.store {
				t.Errorf("store %q, want %q", se.Store, c.store)
			}
		})
	}
	t.Run("host_certificate_refused", func(t *testing.T) {
		ts := newTestTrust(t)
		writeUserFile(t, ts, plain(key))
		if err := decideNow(t, ts, "db.example", 22, hostCert(t, key)); err == nil {
			t.Error("a host certificate was accepted")
		}
	})
}

func TestTrustStoreLocationNotConfigurable(t *testing.T) {
	home := clearLibpqEnv(t)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	elsewhere := filepath.Join(home, "elsewhere")
	for _, env := range []string{"PGMS_TRUST_STORE", "PGMS_KNOWN_HOSTS", "PGMS_CONFIG_DIR", "PGMS_HOME", "SSH_KNOWN_HOSTS"} {
		t.Setenv(env, filepath.Join(elsewhere, env))
	}
	cfg, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	ts, err := newTrustStore()
	if err != nil {
		t.Fatal(err)
	}
	system := "/etc/ssh/ssh_known_hosts"
	if runtime.GOOS == "windows" {
		system = filepath.Join(os.Getenv("ProgramData"), "ssh", "ssh_known_hosts")
	}
	if ts.dir != filepath.Join(cfg, "pgms") || ts.userPath != filepath.Join(home, ".ssh", "known_hosts") || ts.systemPath != system {
		t.Fatalf("locations %s, %s, %s", ts.dir, ts.userPath, ts.systemPath)
	}
	// One store per process: one poller, snapshot and fence epoch.
	if again, _ := newTrustStore(); again != ts {
		t.Error("a second trust store for the same paths")
	}
	if _, err := ts.commitPin(context.Background(), "db.example", 22, testKey(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cfg, "pgms", trustStoreName)); err != nil {
		t.Errorf("the pin is not in the fixed store: %v", err)
	}
	if _, err := os.Stat(elsewhere); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("something was written elsewhere: %v", err)
	}
}

func TestTrustStoreMarkerStates(t *testing.T) {
	key := testKey(t)
	t.Run("first_use", func(t *testing.T) {
		ts := newTestTrust(t)
		if err := decideNow(t, ts, "db.example", 22, key); reasonOf(err) != ReasonHostUnknown {
			t.Fatalf("first use: %v, want unknown", err)
		}
		if _, ok := readStore(t, ts, trustStoreName); ok {
			t.Error("evaluation created the store")
		}
		if _, ok := readStore(t, ts, trustMarkerName); ok {
			t.Error("evaluation created the marker")
		}
		if _, err := ts.commitPin(context.Background(), "db.example", 22, key); err != nil {
			t.Fatal(err)
		}
		if _, ok := readStore(t, ts, trustMarkerName); !ok {
			t.Error("the first commit wrote no marker")
		}
	})
	t.Run("adopt", func(t *testing.T) {
		ts := newTestTrust(t)
		writeStore(t, ts, trustStoreName, pinLine("db.example", key)+"\n")
		if err := decideNow(t, ts, "db.example", 22, key); err != nil {
			t.Fatalf("adopted pin: %v", err)
		}
		if _, ok := readStore(t, ts, trustMarkerName); !ok {
			t.Error("adoption wrote no marker")
		}
	})
	t.Run("lost_pins", func(t *testing.T) {
		ts := newTestTrust(t)
		writeStore(t, ts, trustMarkerName, "")
		writeUserFile(t, ts, "db.example "+keyText(key)+"\n")
		for _, host := range []string{"db.example", "other.example"} {
			if se := storeFailure(t, decideNow(t, ts, host, 22, key)); se.Store != storePGMS {
				t.Errorf("%s: store %q, want pgms", host, se.Store)
			}
		}
		if _, err := ts.commitPin(context.Background(), "other.example", 22, key); reasonOf(err) != ReasonTrustStore {
			t.Errorf("commitPin with lost pins: %v", err)
		}
		if _, ok := readStore(t, ts, trustStoreName); ok {
			t.Error("a store was recreated under a marker")
		}
	})
	t.Run("normal", func(t *testing.T) {
		ts := newTestTrust(t)
		writeStore(t, ts, trustStoreName, pinLine("db.example", key)+"\n")
		writeStore(t, ts, trustMarkerName, "")
		if err := decideNow(t, ts, "db.example", 22, key); err != nil {
			t.Errorf("normal: %v", err)
		}
	})
}

func TestTrustStoreAdoptionWritesMarkerOnly(t *testing.T) {
	ts := newTestTrust(t)
	key := testKey(t)
	data := "# by ssh-keygen\n" + pinLine("[db.example]:2222", key) + "\n"
	writeStore(t, ts, trustStoreName, data)
	f := injectFaults(t, ts)
	if err := decideNow(t, ts, "db.example", 2222, key); err != nil {
		t.Fatal(err)
	}
	if got, want := f.steps(), []string{"barrier " + trustStoreName, "publish " + trustMarkerName}; !slices.Equal(got, want) {
		t.Errorf("adoption steps %v, want %v", got, want)
	}
	if got, _ := readStore(t, ts, trustStoreName); got != data {
		t.Errorf("adoption changed the store: %q", got)
	}
	if err := decideNow(t, ts, "db.example", 2222, key); err != nil || len(f.steps()) != 0 {
		t.Errorf("second evaluation: %v, steps written", err)
	}
}

func TestTrustStoreInterruptedFirstCommit(t *testing.T) {
	key := testKey(t)
	t.Run("crash_before_store_durable", func(t *testing.T) {
		ts := newTestTrust(t)
		f := injectFaults(t, ts)
		f.set("publish "+trustStoreName, "crash")
		if _, err := ts.commitPin(context.Background(), "db.example", 22, key); err == nil {
			t.Fatal("commit survived its crash")
		}
		checkMarkerOrder(t, f.steps())
		f.crash(t)
		if _, ok := readStore(t, ts, trustMarkerName); ok {
			t.Fatal("marker without store")
		}
		if err := decideNow(t, trustStoreIn(filepath.Dir(ts.dir)), "db.example", 22, key); reasonOf(err) != ReasonHostUnknown {
			t.Errorf("after the crash: %v, want unknown", err)
		}
	})
	t.Run("crash_before_marker_durable", func(t *testing.T) {
		ts := newTestTrust(t)
		f := injectFaults(t, ts)
		f.set("publish "+trustMarkerName, "crash")
		if _, err := ts.commitPin(context.Background(), "db.example", 22, key); err == nil {
			t.Fatal("commit survived its crash")
		}
		f.crash(t)
		if _, ok := readStore(t, ts, trustMarkerName); ok {
			t.Fatal("a marker survived that was never durable")
		}
		ts2 := trustStoreIn(filepath.Dir(ts.dir))
		f2 := injectFaults(t, ts2)
		if err := decideNow(t, ts2, "db.example", 22, key); err != nil {
			t.Errorf("adopted after the crash: %v, want the pin", err)
		}
		if got := f2.steps(); !slices.Equal(got, []string{"barrier " + trustStoreName, "publish " + trustMarkerName}) {
			t.Errorf("adoption steps %v", got)
		}
	})
}

func TestTrustAdoptThenDecline(t *testing.T) {
	ts := newTestTrust(t)
	key := testKey(t)
	data := pinLine("other.example", testKey(t)) + "\n"
	writeStore(t, ts, trustStoreName, data)
	// The evaluation that raises the prompt adopts the store; the prompt is
	// declined: nothing more is written.
	if err := decideNow(t, ts, "db.example", 22, key); reasonOf(err) != ReasonHostUnknown {
		t.Fatalf("decision %v, want unknown (the TOFU prompt)", err)
	}
	if _, ok := readStore(t, ts, trustMarkerName); !ok {
		t.Error("the adoption marker is missing")
	}
	if got, _ := readStore(t, ts, trustStoreName); got != data {
		t.Errorf("the store changed: %q", got)
	}
}

func TestDurablePublishFailureAtEachStep(t *testing.T) {
	t.Run("trust", func(t *testing.T) {
		key := testKey(t)
		commitFails := func(t *testing.T, ts *trustStore, f *fsFaults) {
			t.Helper()
			if _, err := ts.commitPin(context.Background(), "db.example", 22, key); reasonOf(err) != ReasonTrustStore {
				t.Fatalf("commit: %v, want %s", err, ReasonTrustStore)
			}
			checkMarkerOrder(t, f.steps())
		}
		t.Run("store_not_applied", func(t *testing.T) {
			ts := newTestTrust(t)
			f := injectFaults(t, ts)
			f.set("publish "+trustStoreName, "fail")
			commitFails(t, ts, f)
			if _, ok := readStore(t, ts, trustStoreName); ok {
				t.Error("store written")
			}
			if _, ok := readStore(t, ts, trustMarkerName); ok {
				t.Error("marker written")
			}
			if err := decideNow(t, ts, "db.example", 22, key); reasonOf(err) != ReasonHostUnknown {
				t.Errorf("next evaluation %v, want unknown", err)
			}
		})
		for _, step := range []string{"store_uncertain", "marker_not_applied", "marker_uncertain"} {
			t.Run(step, func(t *testing.T) {
				ts := newTestTrust(t)
				f := injectFaults(t, ts)
				which, mode, _ := strings.Cut(step, "_")
				name := map[string]string{"store": trustStoreName, "marker": trustMarkerName}[which]
				f.set("publish "+name, map[string]string{"uncertain": "uncertain", "not_applied": "fail"}[mode])
				commitFails(t, ts, f)
				if which == "store" {
					if _, ok := readStore(t, ts, trustMarkerName); ok {
						t.Error("marker after an uncertain store")
					}
				}
				// The next evaluation reloads the disk, adopts the store
				// with its barrier and only then writes the marker.
				if err := decideNow(t, ts, "db.example", 22, key); err != nil {
					t.Fatalf("next evaluation: %v, want the pin from disk", err)
				}
				steps := f.steps()
				checkMarkerOrder(t, steps)
				if step != "marker_uncertain" && !slices.Equal(steps, []string{"barrier " + trustStoreName, "publish " + trustMarkerName}) {
					t.Errorf("next evaluation steps %v", steps)
				}
			})
		}
		t.Run("barrier", func(t *testing.T) {
			ts := newTestTrust(t)
			writeStore(t, ts, trustStoreName, pinLine("db.example", key)+"\n")
			f := injectFaults(t, ts)
			f.set("barrier "+trustStoreName, "fail")
			if se := storeFailure(t, decideNow(t, ts, "db.example", 22, key)); se.Store != storePGMS {
				t.Errorf("store %q", se.Store)
			}
			if _, ok := readStore(t, ts, trustMarkerName); ok || len(f.steps()) != 0 {
				t.Fatal("marker written after a failed barrier")
			}
			if err := decideNow(t, ts, "db.example", 22, key); err != nil {
				t.Fatalf("retry: %v", err)
			}
			if got := f.steps(); !slices.Equal(got, []string{"barrier " + trustStoreName, "publish " + trustMarkerName}) {
				t.Errorf("retry steps %v", got)
			}
		})
		t.Run("crash_before_marker_sync", func(t *testing.T) {
			ts := newTestTrust(t)
			f := injectFaults(t, ts)
			f.set("publish "+trustMarkerName, "crash")
			ts.commitPin(context.Background(), "db.example", 22, key)
			f.crash(t)
			if _, ok := readStore(t, ts, trustMarkerName); ok {
				t.Fatal("marker over a crash")
			}
			ts2 := trustStoreIn(filepath.Dir(ts.dir))
			f2 := injectFaults(t, ts2)
			if err := decideNow(t, ts2, "db.example", 22, key); err != nil {
				t.Fatal(err)
			}
			if got := f2.steps(); !slices.Equal(got, []string{"barrier " + trustStoreName, "publish " + trustMarkerName}) {
				t.Errorf("adoption after the crash: %v", got)
			}
		})
	})
}

// trustHelperEnv selects TestHelperTrustProcess's job in a re-executed test
// binary.
const trustHelperEnv = "PGMS_TRUST_HELPER"

// startTrustCommit runs a helper process that, once sent a line, commits key
// for host:port in the store below root and prints "ok" or the reason.
func startTrustCommit(t *testing.T, root, host string, port int, key ssh.PublicKey) (func(), func() string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperTrustProcess$")
	cmd.Env = append(os.Environ(), trustHelperEnv+"=commit", "PGMS_HELPER_DIR="+root,
		"PGMS_HELPER_ARG="+host+" "+strconv.Itoa(port)+" "+keyText(key))
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	r := bufio.NewReader(out)
	if line, _ := r.ReadString('\n'); strings.TrimSpace(line) != "ready" {
		t.Fatalf("helper: %q", line)
	}
	return func() { fmt.Fprintln(in) }, func() string {
		line, _ := r.ReadString('\n')
		return strings.TrimSpace(line)
	}
}

// TestHelperTrustProcess is the helper-process side of TestTOFUTwoProcesses.
func TestHelperTrustProcess(t *testing.T) {
	if os.Getenv(trustHelperEnv) != "commit" {
		t.Skip("helper process only")
	}
	f := strings.Fields(os.Getenv("PGMS_HELPER_ARG"))
	port, _ := strconv.Atoi(f[1])
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(f[2] + " " + f[3]))
	if err != nil {
		fmt.Println(err)
		return
	}
	ts := trustStoreIn(os.Getenv("PGMS_HELPER_DIR"))
	fmt.Println("ready")
	bufio.NewReader(os.Stdin).ReadString('\n')
	if _, err := ts.commitPin(context.Background(), f[0], port, key); err != nil {
		fmt.Println(reasonOf(err))
	} else {
		fmt.Println("ok")
	}
	os.Stdout.Sync()
}

func TestTOFUTwoProcesses(t *testing.T) {
	root := t.TempDir()
	k1, k2 := testKey(t), testKey(t)
	t.Run("same_endpoint", func(t *testing.T) {
		go1, res1 := startTrustCommit(t, root, "db.example", 22, k1)
		go2, res2 := startTrustCommit(t, root, "db.example", 22, k2)
		go1()
		go2()
		got := []string{res1(), res2()}
		slices.Sort(got)
		if !slices.Equal(got, []string{"ok", ReasonHostKeyMismatch}) {
			t.Fatalf("results %v, want one ok and one %s", got, ReasonHostKeyMismatch)
		}
		ts := trustStoreIn(root)
		e1, e2 := decideNow(t, ts, "db.example", 22, k1), decideNow(t, ts, "db.example", 22, k2)
		if (e1 == nil) == (e2 == nil) {
			t.Errorf("one durable winner: k1 %v, k2 %v", e1, e2)
		}
		loser := k2
		if e1 != nil {
			loser = k1
		}
		if err := decideNow(t, ts, "db.example", 22, loser); reasonOf(err) != ReasonHostKeyMismatch {
			t.Errorf("the conflicting key: %v, want refused", err)
		}
	})
	t.Run("different_endpoints", func(t *testing.T) {
		go1, res1 := startTrustCommit(t, root, "a.example", 22, k1)
		go2, res2 := startTrustCommit(t, root, "b.example", 2222, k2)
		go1()
		go2()
		if r1, r2 := res1(), res2(); r1 != "ok" || r2 != "ok" {
			t.Fatalf("results %s, %s", r1, r2)
		}
		ts := trustStoreIn(root)
		if e1, e2 := decideNow(t, ts, "a.example", 22, k1), decideNow(t, ts, "b.example", 2222, k2); e1 != nil || e2 != nil {
			t.Errorf("both pins must survive: %v, %v", e1, e2)
		}
	})
}

func TestTOFUApprovalBoundToCommittedDecision(t *testing.T) {
	ts := newTestTrust(t)
	k1, k2, k3 := testKey(t), testKey(t), testKey(t)
	ctx := context.Background()
	if err := decideNow(t, ts, "db.example", 2222, k1); reasonOf(err) != ReasonHostUnknown {
		t.Fatalf("prompt decision %v", err)
	}
	c, err := ts.commitPin(ctx, "db.example", 2222, k1)
	if err != nil {
		t.Fatal(err)
	}
	if c.token != "[db.example]:2222" || string(c.key.Marshal()) != string(k1.Marshal()) {
		t.Fatalf("committed %q %v", c.token, c.key)
	}
	cb := ts.tracedHostKeyCallback(ctx, "db.example", 2222, c, nil)
	if err := cb("db.example:2222", nil, k1); err != nil {
		t.Fatalf("fresh handshake on the committed key: %v", err)
	}
	if err := cb("db.example:2222", nil, k2); reasonOf(err) != ReasonHostKeyMismatch {
		t.Errorf("another key on the fresh handshake: %v, want mismatch", err)
	}
	if _, err := trustStoreIn(filepath.Dir(ts.dir)).commitPin(ctx, "other.example", 22, k2); err != nil {
		t.Fatal(err)
	}
	if err := cb("db.example:2222", nil, k1); err != nil {
		t.Errorf("after an unrelated edit: %v", err)
	}
	writeUserFile(t, ts, "[db.example]:2222 "+keyText(k3)+"\n")
	if err := cb("db.example:2222", nil, k1); reasonOf(err) != ReasonHostKeyMismatch {
		t.Errorf("after a conflicting edit: %v, want mismatch", err)
	}
}

// TestTrustReportFileState: the report's perm field is the file policy's
// verdict, not the file's type: a regular store with a second link is a
// problem.
func TestTrustReportFileState(t *testing.T) {
	ts := newTestTrust(t)
	if got := ts.fileState(storePGMS, ts.storePath()); got != "exists=no perm=ok" {
		t.Errorf("no store: %s", got)
	}
	writeStore(t, ts, trustStoreName, "")
	if got := ts.fileState(storePGMS, ts.storePath()); got != "exists=yes perm=ok" {
		t.Errorf("store: %s", got)
	}
	if err := os.Link(ts.storePath(), filepath.Join(ts.dir, "second")); err != nil {
		t.Skip("no hard links:", err)
	}
	if got := ts.fileState(storePGMS, ts.storePath()); got != "exists=yes perm=problem" {
		t.Errorf("store with two links: %s", got)
	}
	writeUserFile(t, ts, "")
	if got := ts.fileState(storeUser, ts.userPath); got != "exists=yes perm=ok" {
		t.Errorf("user file: %s", got)
	}
}

// replacePin makes the fixture's pgMS store pin another key for its
// bastion and returns the trust store.
func replacePin(t *testing.T, f *tunnelFixture) *trustStore {
	t.Helper()
	ts, err := newTrustStore()
	if err != nil {
		t.Fatal(err)
	}
	_, other := newEd25519(t)
	addr := net.JoinHostPort(f.conn.SSH.Host, strconv.Itoa(f.conn.SSH.Port))
	if err := os.WriteFile(ts.storePath(), []byte(knownhosts.Line([]string{knownhosts.Normalize(addr)}, other.PublicKey())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return ts
}

// TestTrustRecheckAtChannelOpen: a channel opens on a live session only
// while the current trust decision accepts its key — checked at the open,
// not at the next poll.
func TestTrustRecheckAtChannelOpen(t *testing.T) {
	f := newTunnelFixture(t)
	tr := captureTrace(t)
	a, err := Connect(t.Context(), f.conn, RoleQuery)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	a.ssh.s.mu.Lock()
	g := a.ssh.s.cur
	a.ssh.s.mu.Unlock()
	ts := replacePin(t, f)
	// The edit read, its retirements not yet run.
	ts.mu.Lock()
	ts.snap = ts.load()
	ts.mu.Unlock()
	_, err = Connect(t.Context(), f.conn, RoleQuery)
	se := wantReason(t, err, ReasonHostKeyMismatch, SSHPhaseHostKey)
	if !g.set.isRetired() {
		t.Error("the refused generation is live")
	}
	// The first channel is refused at its open; a fallback's redial then
	// meets the same key at the handshake.
	ch := tr.attempts("channel")
	wantFail(t, tr, ch[len(ch)-1], "phase=hostkey", "reason=ssh-host-key-mismatch")
	wantFail(t, tr, se.AttemptID, "phase=hostkey", "reason=ssh-host-key-mismatch")
	if !slices.Contains(tr.attempts("redial"), se.AttemptID) {
		t.Errorf("%s is not a redial attempt", se.AttemptID)
	}
}

// TestTrustStallAtConnectIsTrustStore: a caller's deadline during the
// login's trust read is the trust store's failure, in phase hostkey —
// no TCP has started (D151).
func TestTrustStallAtConnectIsTrustStore(t *testing.T) {
	f := newTunnelFixture(t)
	ts, err := newTrustStore()
	if err != nil {
		t.Fatal(err)
	}
	st := stallReads(ts, nil)
	st.stall.Store(true)
	unstallOnCleanup(t, ts, st)
	var reading atomic.Bool
	load := ts.read
	ts.read = func() *trustSnap {
		reading.Store(true)
		return load()
	}
	_, err = Connect(armWhen(t.Context(), reading.Load), f.conn, RoleQuery)
	wantReason(t, err, ReasonTrustStore, SSHPhaseHostKey)
}

// TestTrustStallInCallbackIsTrustStore: a read stalling in the handshake's
// host-key callback, past the caller's deadline, is the store's.
func TestTrustStallInCallbackIsTrustStore(t *testing.T) {
	f := newTunnelFixture(t)
	ts, err := newTrustStore()
	if err != nil {
		t.Fatal(err)
	}
	st := stallReads(ts, nil)
	unstallOnCleanup(t, ts, st)
	load := ts.read
	var reads atomic.Int32
	ts.read = func() *trustSnap {
		// The login's own read passes; the callback's stalls.
		st.stall.Store(reads.Add(1) > 1)
		return load()
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err = Connect(ctx, f.conn, RoleQuery)
	wantReason(t, err, ReasonTrustStore, SSHPhaseHostKey)
}

// TestTrustRecheckKeepsStore: a refusal at a channel open names the store
// line that refused it.
func TestTrustRecheckKeepsStore(t *testing.T) {
	f := newTunnelFixture(t)
	f.conn.SSLMode = "disable"
	a, err := Connect(t.Context(), f.conn, RoleQuery)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	ts := replacePin(t, f)
	ts.mu.Lock()
	ts.snap = ts.load()
	ts.mu.Unlock()
	_, err = Connect(t.Context(), f.conn, RoleQuery)
	if se := wantReason(t, err, ReasonHostKeyMismatch, SSHPhaseHostKey); se.Store == "" || se.StoreLine == 0 {
		t.Errorf("store %q line %d, want the refusing pin", se.Store, se.StoreLine)
	}
}

// TestHostKeyRefusalLine: a handshake's refused host key is one hostkey
// fail line carrying the key, each store's result and the decision.
func TestHostKeyRefusalLine(t *testing.T) {
	f := newTunnelFixture(t)
	replacePin(t, f)
	tr := captureTrace(t)
	_, err := Connect(t.Context(), f.conn, RoleQuery)
	se := wantReason(t, err, ReasonHostKeyMismatch, SSHPhaseHostKey)
	want := regexp.MustCompile(`^ssh: attempt=` + se.AttemptID + ` phase=hostkey result=fail dur_ms=\d+ reason=ssh-host-key-mismatch ` +
		`type=ssh-ed25519 fp=SHA256:\S+ store\.pgms="[^"]+:1:mismatch" store\.user="[^"]+:0:unknown" store\.system="[^"]+:0:unknown" decision=refuse$`)
	if fails := tr.fails(); !slices.ContainsFunc(fails, want.MatchString) {
		t.Errorf("fail lines %q, want one matching %s", fails, want)
	}
}

// TestTrustChangeRetireTraced: a refresh refusing a live session's key
// retires it with a trust-change event on its session attempt.
func TestTrustChangeRetireTraced(t *testing.T) {
	f := newTunnelFixture(t)
	tr := captureTrace(t)
	a, err := Connect(t.Context(), f.conn, RoleQuery)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	a.ssh.s.mu.Lock()
	g := a.ssh.s.cur
	a.ssh.s.mu.Unlock()
	// The retire never waits on the trace.
	g.attempt.rec.mu.Lock()
	if _, err := replacePin(t, f).evaluate(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, g.set.isRetired)
	g.attempt.rec.mu.Unlock()
	gen := " gen=" + strconv.FormatUint(g.id, 10)
	waitFor(t, func() bool { return strings.Contains(strings.Join(tr.all(), "\n"), "cause=trust-change"+gen) })
	text := strings.Join(tr.all(), "\n")
	if !strings.Contains(text, "attempt="+g.attempt.id+" phase=session result=ok") ||
		!strings.Contains(text, "event=trust-change"+gen) || !strings.Contains(text, "event=retire cause=trust-change"+gen) {
		t.Errorf("trace:\n%s", text)
	}
}

// retireLog records when each session's retire ran.
type retireLog struct {
	mu sync.Mutex
	at map[string]time.Time
}

func (l *retireLog) fn(name string) func() {
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.at == nil {
			l.at = map[string]time.Time{}
		}
		l.at[name] = time.Now()
	}
}

func (l *retireLog) get(name string) (time.Time, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	at, ok := l.at[name]
	return at, ok
}

// pinned is a trust store with key pinned for db.example and other.example,
// both evaluated.
func pinned(t *testing.T, key ssh.PublicKey) *trustStore {
	t.Helper()
	ts := newTestTrust(t)
	for _, host := range []string{"db.example", "other.example"} {
		if _, err := ts.commitPin(context.Background(), host, 22, key); err != nil {
			t.Fatal(err)
		}
		if err := decideNow(t, ts, host, 22, key); err != nil {
			t.Fatal(err)
		}
	}
	return ts
}

func publish(t *testing.T, ts *trustStore, host string, key ssh.PublicKey, retire func()) *trustSession {
	t.Helper()
	s, err := ts.publishSession(host, 22, key, retire)
	if err != nil {
		t.Fatalf("publishSession(%s): %v", host, err)
	}
	return s
}

// stalling makes ts's refreshes wait for release while stall is set, then
// return result (or a fresh read).
type stalling struct {
	stall   atomic.Bool
	release chan struct{}
	result  *trustSnap
}

func stallReads(ts *trustStore, result *trustSnap) *stalling {
	s := &stalling{release: make(chan struct{}), result: result}
	load := ts.read
	ts.read = func() *trustSnap {
		if s.stall.Load() {
			<-s.release
			if s.result != nil {
				return s.result
			}
		}
		return load()
	}
	return s
}

// unstallOnCleanup releases st's reads when t ends, its stalled read
// returned before t's directories are removed.
func unstallOnCleanup(t *testing.T, ts *trustStore, st *stalling) {
	t.Cleanup(func() {
		close(st.release)
		ts.evaluate(context.Background())
	})
}

// badSnap is a snapshot that refuses every endpoint.
func badSnap(t *testing.T) *trustSnap {
	bad := newTestTrust(t)
	writeStore(t, bad, trustStoreName, "garbage\n")
	writeStore(t, bad, trustMarkerName, "")
	return bad.load()
}

func TestTrustChangeDetectedWithin5s(t *testing.T) {
	for _, offset := range []time.Duration{0, 500 * time.Millisecond, 1999 * time.Millisecond, 2 * time.Second, 3 * time.Second} {
		t.Run(offset.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				key := testKey(t)
				ts := pinned(t, key)
				var log retireLog
				s1 := publish(t, ts, "db.example", key, log.fn("db"))
				s2 := publish(t, ts, "other.example", key, log.fn("other"))
				time.Sleep(offset)
				edit := time.Now()
				writeUserFile(t, ts, "db.example "+keyText(testKey(t))+"\n")
				time.Sleep(5 * time.Second)
				synctest.Wait()
				if at, ok := log.get("db"); !ok || at.Sub(edit) > 5*time.Second {
					t.Errorf("affected session retired %v (%v after the edit), want within 5 s", ok, at.Sub(edit))
				}
				if _, ok := log.get("other"); ok {
					t.Error("an unaffected endpoint was retired")
				}
				if err := ts.checkOpen(s1); reasonOf(err) != ReasonHostKeyMismatch {
					t.Errorf("open on the retired session: %v", err)
				}
				if err := ts.checkOpen(s2); err != nil {
					t.Errorf("open on the unaffected session: %v", err)
				}
				ts.endSession(s1)
				ts.endSession(s2)
			})
		})
	}
}

func TestTrustEditJustAfterPoll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		key := testKey(t)
		ts := pinned(t, key)
		var log retireLog
		s := publish(t, ts, "db.example", key, log.fn("db"))
		time.Sleep(trustPollEvery)
		synctest.Wait() // the tick has read the unchanged store
		time.Sleep(time.Nanosecond)
		edit := time.Now()
		writeUserFile(t, ts, "db.example "+keyText(testKey(t))+"\n")
		time.Sleep(trustPollEvery - 2*time.Nanosecond)
		synctest.Wait()
		if _, ok := log.get("db"); ok {
			t.Fatal("retired before a tick saw the edit")
		}
		time.Sleep(3 * time.Second)
		synctest.Wait()
		if at, ok := log.get("db"); !ok || at.Sub(edit) > 5*time.Second {
			t.Errorf("retired %v, %v after the edit; want within 5 s", ok, at.Sub(edit))
		}
		ts.endSession(s)
	})
}

func TestTrustRecheckAtAcceptPublishOpen(t *testing.T) {
	ctx := context.Background()
	key := testKey(t)
	conflict := func(t *testing.T, ts *trustStore) { writeUserFile(t, ts, "db.example "+keyText(testKey(t))+"\n") }
	t.Run("accept", func(t *testing.T) {
		ts := newTestTrust(t)
		if err := decideNow(t, ts, "db.example", 22, key); reasonOf(err) != ReasonHostUnknown {
			t.Fatalf("prompt: %v", err)
		}
		conflict(t, ts)
		if _, err := ts.commitPin(ctx, "db.example", 22, key); reasonOf(err) != ReasonHostKeyMismatch {
			t.Errorf("accept after a conflicting edit: %v, want mismatch", err)
		}
		if _, ok := readStore(t, ts, trustStoreName); ok {
			t.Error("a pin was written")
		}
	})
	t.Run("publish", func(t *testing.T) {
		ts := pinned(t, key)
		conflict(t, ts)
		if _, err := ts.evaluate(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := ts.publishSession("db.example", 22, key, func() {}); reasonOf(err) != ReasonHostKeyMismatch {
			t.Errorf("publish after a conflicting edit: %v, want mismatch", err)
		}
	})
	t.Run("open", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ts := pinned(t, key)
			var log retireLog
			s := publish(t, ts, "db.example", key, log.fn("db"))
			if err := ts.checkOpen(s); err != nil {
				t.Fatalf("open: %v", err)
			}
			conflict(t, ts)
			if _, err := ts.evaluate(ctx); err != nil {
				t.Fatal(err)
			}
			if err := ts.checkOpen(s); reasonOf(err) != ReasonHostKeyMismatch {
				t.Errorf("open after a conflicting edit: %v, want mismatch", err)
			}
			synctest.Wait()
			if _, ok := log.get("db"); !ok {
				t.Error("the session was not retired")
			}
			ts.endSession(s)
		})
	})
}

func TestTrustRefreshNearDeadline(t *testing.T) {
	for _, c := range []struct {
		name  string
		delay time.Duration
		late  bool
	}{{"in_time", trustWatchdog - time.Millisecond, false}, {"late", trustWatchdog + time.Millisecond, true}} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				key := testKey(t)
				ts := pinned(t, key)
				load := ts.read
				ts.read = func() *trustSnap {
					time.Sleep(c.delay)
					return load()
				}
				var log retireLog
				start := time.Now()
				s := publish(t, ts, "db.example", key, log.fn("db"))
				time.Sleep(trustPollEvery + c.delay + time.Millisecond)
				synctest.Wait()
				at, retired := log.get("db")
				if retired != c.late {
					t.Fatalf("retired %v, want %v", retired, c.late)
				}
				if !c.late {
					if err := ts.checkOpen(s); err != nil {
						t.Errorf("open after an in-time refresh: %v", err)
					}
					ts.endSession(s)
					time.Sleep(c.delay) // the next tick's refresh returns
					synctest.Wait()     // its reads done before TempDir's cleanup
					return
				}
				if d := at.Sub(start); d > trustPollEvery+3*time.Second {
					t.Errorf("retired %v after start, want by the tick's deadline", d)
				}
				// The late result was discarded: the fence holds.
				if _, err := ts.publishSession("db.example", 22, key, func() {}); reasonOf(err) != ReasonTrustStore {
					t.Errorf("publish after a discarded result: %v, want %s", err, ReasonTrustStore)
				}
				ts.endSession(s)
				if err := decideNow(t, ts, "db.example", 22, key); err != nil {
					t.Fatalf("fresh refresh: %v", err)
				}
				s = publish(t, ts, "db.example", key, func() {})
				ts.endSession(s)
			})
		})
	}
}

func TestTrustRefreshNeverReturns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		key := testKey(t)
		ts := pinned(t, key)
		st := stallReads(ts, nil)
		st.stall.Store(true)
		var log retireLog
		start := time.Now()
		s := publish(t, ts, "db.example", key, log.fn("db"))
		s2 := publish(t, ts, "other.example", key, log.fn("other"))
		time.Sleep(trustPollEvery + trustWatchdog)
		synctest.Wait()
		for _, name := range []string{"db", "other"} {
			if at, ok := log.get(name); !ok || at.Sub(start) > trustPollEvery+3*time.Second {
				t.Errorf("%s retired %v at %v, want by T+3 s", name, ok, at.Sub(start))
			}
		}
		for _, sess := range []*trustSession{s, s2} {
			if err := ts.checkOpen(sess); reasonOf(err) != ReasonTrustStore {
				t.Errorf("open on a fenced session: %v", err)
			}
		}
		if _, err := ts.publishSession("db.example", 22, key, func() {}); reasonOf(err) != ReasonTrustStore {
			t.Errorf("new session while fenced: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		if _, err := ts.evaluate(ctx); reasonOf(err) != ReasonTrustStore {
			t.Errorf("connect on a stalled refresh: %v, want %s", err, ReasonTrustStore)
		}
		cancel()
		close(st.release)
		synctest.Wait()
		ts.endSession(s)
		ts.endSession(s2)
	})
}

func TestTrustRefreshStallFailsClosed(t *testing.T) {
	t.Run("connect", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			key := testKey(t)
			ts := pinned(t, key)
			st := stallReads(ts, nil)
			st.stall.Store(true)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			start := time.Now()
			if err := ts.tracedHostKeyCallback(ctx, "db.example", 22, nil, nil)("db.example:22", nil, key); reasonOf(err) != ReasonTrustStore {
				t.Errorf("handshake on a stalled refresh: %v, want %s", err, ReasonTrustStore)
			}
			if d := time.Since(start); d != time.Second {
				t.Errorf("refused after %v, want at the connect's deadline", d)
			}
			close(st.release)
			synctest.Wait()
		})
	})
	t.Run("both_slots_stuck", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			key := testKey(t)
			ts := pinned(t, key)
			st := stallReads(ts, nil)
			st.stall.Store(true)
			for range 2 {
				ctx, cancel := context.WithTimeout(context.Background(), trustWatchdog)
				if _, err := ts.evaluate(ctx); reasonOf(err) != ReasonTrustStore {
					t.Fatalf("stalled refresh: %v", err)
				}
				cancel()
			}
			start := time.Now()
			if _, err := ts.evaluate(context.Background()); reasonOf(err) != ReasonTrustStore || time.Since(start) != 0 {
				t.Errorf("both slots stuck: %v after %v, want %s at once", err, time.Since(start), ReasonTrustStore)
			}
			close(st.release)
			synctest.Wait()
			st.stall.Store(false)
			if err := decideNow(t, ts, "db.example", 22, key); err != nil {
				t.Errorf("after the stuck refreshes returned: %v", err)
			}
		})
	})
}

// TestTrustOlderRefreshNeverReplacesNewer: a refresh started first and
// returning last is not published over a newer one.
func TestTrustOlderRefreshNeverReplacesNewer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		key := testKey(t)
		ts := pinned(t, key)
		bad, release := badSnap(t), make(chan struct{})
		load := ts.read
		var calls atomic.Int32
		ts.read = func() *trustSnap {
			if calls.Add(1) == 1 {
				<-release
				return bad
			}
			return load()
		}
		go ts.evaluate(context.Background())
		synctest.Wait()
		if err := decideNow(t, ts, "db.example", 22, key); err != nil {
			t.Fatal(err)
		}
		close(release)
		synctest.Wait()
		s, err := ts.publishSession("db.example", 22, key, func() {})
		if err != nil {
			t.Fatalf("the older refresh replaced the newer: %v", err)
		}
		ts.endSession(s)
	})
}

// TestTrustStaleRefreshNotReturned: a wait on an older refresh, returning
// after a newer one published a refusal, decides on the newer snapshot.
func TestTrustStaleRefreshNotReturned(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		key := testKey(t)
		ts := pinned(t, key)
		bad, release := badSnap(t), make(chan struct{})
		load := ts.read
		var calls atomic.Int32
		ts.read = func() *trustSnap {
			if calls.Add(1) == 1 {
				<-release
				return load()
			}
			return bad
		}
		older := make(chan error, 1)
		go func() {
			snap, err := ts.evaluate(context.Background())
			if err == nil {
				err = snap.decide(endpointDial("db.example", 22), key)
			}
			older <- err
		}()
		synctest.Wait()
		if decideNow(t, ts, "db.example", 22, key) == nil {
			t.Fatal("the newer refresh accepted")
		}
		close(release)
		if err := <-older; err == nil {
			t.Error("the older refresh's accepting snapshot was returned after a newer refusal")
		}
	})
}

// TestTrustWaitCancelAndDeadline: a canceled wait is canceled, not a trust
// failure; a pin commit past its deadline is a timeout.
func TestTrustWaitCancelAndDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		key := testKey(t)
		ts := pinned(t, key)
		st := stallReads(ts, nil)
		st.stall.Store(true)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := ts.evaluate(ctx); reasonOf(err) != ReasonCanceled {
			t.Errorf("canceled wait: %v, want %s", err, ReasonCanceled)
		}
		close(st.release)
		synctest.Wait()
		ctx, cancel = context.WithTimeout(context.Background(), time.Millisecond)
		defer cancel()
		time.Sleep(time.Second)
		if _, err := ts.commitPin(ctx, "new.example", 22, key); reasonOf(err) != ReasonTimeout {
			t.Errorf("commit past its deadline: %v, want %s", err, ReasonTimeout)
		}
	})
}

// TestTrustStaleWorkersNotJoined: with both slots held by refreshes the
// fence made stale, a connect fails closed at once rather than wait on one.
func TestTrustStaleWorkersNotJoined(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		key := testKey(t)
		ts := pinned(t, key)
		st := stallReads(ts, nil)
		st.stall.Store(true)
		for range trustWorkers {
			go ts.evaluate(context.Background())
		}
		synctest.Wait()
		ts.mu.Lock()
		ts.fenceLocked()
		ts.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		start := time.Now()
		if _, err := ts.evaluate(ctx); reasonOf(err) != ReasonTrustStore || time.Since(start) != 0 {
			t.Errorf("stale slots: %v after %v, want %s at once", err, time.Since(start), ReasonTrustStore)
		}
		close(st.release)
		synctest.Wait()
	})
}

// TestTrustPinAppendAfterUnterminatedLine: a pin appended to a store whose
// last line has no newline starts a line of its own.
func TestTrustPinAppendAfterUnterminatedLine(t *testing.T) {
	key := testKey(t)
	ts := pinned(t, key)
	data, _ := readStore(t, ts, trustStoreName)
	writeStore(t, ts, trustStoreName, strings.TrimRight(data, "\n"))
	if _, err := ts.commitPin(context.Background(), "new.example", 22, key); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"other.example", "new.example"} {
		if err := decideNow(t, ts, host, 22, key); err != nil {
			t.Errorf("%s: %v", host, err)
		}
	}
}

func TestTrustRecoveryAfterWatchdogRetire(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		key := testKey(t)
		ts := pinned(t, key)
		st := stallReads(ts, badSnap(t))
		st.stall.Store(true)
		var log retireLog
		s := publish(t, ts, "db.example", key, log.fn("db"))
		time.Sleep(trustPollEvery + trustWatchdog)
		synctest.Wait()
		if _, ok := log.get("db"); !ok {
			t.Fatal("the watchdog retired nothing")
		}
		ts.endSession(s)
		if _, err := ts.publishSession("db.example", 22, key, func() {}); reasonOf(err) != ReasonTrustStore {
			t.Errorf("publish while fenced: %v", err)
		}
		// The poller stopped; the next connect starts a fresh refresh.
		st.stall.Store(false)
		if err := decideNow(t, ts, "db.example", 22, key); err != nil {
			t.Fatalf("connect after the watchdog: %v", err)
		}
		s = publish(t, ts, "db.example", key, func() {})
		// The stuck refresh returns a refusing snapshot: stale, discarded.
		close(st.release)
		synctest.Wait()
		if err := ts.checkOpen(s); err != nil {
			t.Errorf("open after the stale result: %v", err)
		}
		ts.endSession(s)
	})
}

func TestTrustChangeRetiresAffectedSessionsAcrossProcesses(t *testing.T) {
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("no ssh-keygen installed")
	}
	key := testKey(t)
	ts := pinned(t, key)
	var log retireLog
	s1 := publish(t, ts, "db.example", key, log.fn("db"))
	s2 := publish(t, ts, "other.example", key, log.fn("other"))
	defer ts.endSession(s1)
	defer ts.endSession(s2)
	edit := time.Now()
	if out, err := exec.Command(keygen, "-R", "db.example", "-f", filepath.Join(ts.dir, trustStoreName)).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen -R: %v: %s", err, out)
	}
	for time.Since(edit) < 6*time.Second {
		if _, ok := log.get("db"); ok {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if at, ok := log.get("db"); !ok || at.Sub(edit) > 5*time.Second {
		t.Fatalf("affected session retired %v, %v after the edit; want within 5 s", ok, at.Sub(edit))
	}
	if _, ok := log.get("other"); ok {
		t.Error("the unaffected endpoint was retired")
	}
	if err := ts.checkOpen(s1); reasonOf(err) != ReasonHostUnknown {
		t.Errorf("open on the removed pin: %v, want %s", err, ReasonHostUnknown)
	}
	if err := ts.checkOpen(s2); err != nil {
		t.Errorf("open on the kept pin: %v", err)
	}
}
