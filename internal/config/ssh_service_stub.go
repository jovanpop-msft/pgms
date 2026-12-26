package config

// Service stubs (data-model "Service stub"): an SSH connection under an
// ambient PGSERVICE dials with a service file pgMS wrote, holding only
// "[<name>]", so the user's service file is read once, by EffectiveSSHTLS,
// and never again by pgx.

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

// ErrServiceStub is a stub that could not be created, locked or verified.
var ErrServiceStub = errors.New("service stub file refused")

var stubPattern = regexp.MustCompile(`^pgservice-stub-([0-9a-f]{16})(\.lock|-[0-9a-f]{16}\.conf)$`)

// ServiceStubs are this process's stubs in the config directory: one per
// service name, reference-counted, under an instance lock held for the
// process's life so that another instance's Sweep leaves them alone.
type ServiceStubs struct {
	p        *PrivateDir
	instance string
	mu       sync.Mutex
	lock     *os.File
	stubs    map[string]*serviceStub
}

type serviceStub struct {
	file string
	f    *os.File // held for the stub's life
	id   fileID
	refs int
}

func NewServiceStubs(p *PrivateDir) *ServiceStubs {
	b := make([]byte, 8)
	rand.Read(b)
	return &ServiceStubs{p: p, instance: hex.EncodeToString(b), stubs: map[string]*serviceStub{}}
}

func stubErr(err error) error { return fmt.Errorf("%w: %v", ErrServiceStub, err) }

func sameFile(id fileID) func(fileFacts) bool { return func(f fileFacts) bool { return f.id == id } }

func (s *ServiceStubs) lockName() string { return "pgservice-stub-" + s.instance + ".lock" }

// Acquire is the path of service name's stub, created exclusively on first
// use and re-verified on its handle at every later one; "" for no service.
// Each Acquire needs a Release.
func (s *ServiceStubs) Acquire(name string) (string, error) {
	if name == "" {
		return "", nil
	}
	if strings.ContainsAny(name, "\r\n") {
		return "", fmt.Errorf("%w: the service name holds a line break", ErrServiceStub)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.stubs[name]
	if st == nil {
		var err error
		if st, err = s.create(name); err != nil {
			return "", stubErr(err)
		}
		s.stubs[name] = st
	} else if err := s.verify(name, st); err != nil {
		return "", err
	}
	st.refs++
	return filepath.Join(s.p.path, st.file), nil
}

func (s *ServiceStubs) create(name string) (*serviceStub, error) {
	if s.lock == nil {
		// Another instance's Sweep can take and delete the new lock before
		// it is locked: create it again.
		var err error
		for range 3 {
			if s.lock, err = s.p.lockOnce(s.lockName(), openCreate); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err != nil {
			return nil, err
		}
	}
	h := sha256.Sum256([]byte(name))
	st := &serviceStub{file: "pgservice-stub-" + s.instance + "-" + hex.EncodeToString(h[:8]) + ".conf"}
	f, facts, err := s.p.open(st.file, openCreate)
	if err != nil {
		return nil, err
	}
	st.f, st.id = f, facts.id
	if _, err = f.WriteString("[" + name + "]\n"); err == nil {
		err = f.Sync()
	}
	if err != nil {
		f.Close()
		s.p.d.remove(st.file, sameFile(st.id))
		return nil, err
	}
	return st, nil
}

// verify checks the held stub is still the named, unchanged file.
func (s *ServiceStubs) verify(name string, st *serviceStub) error {
	h, err := s.p.d.stat(st.f)
	var post fileFacts
	if err == nil {
		post, err = s.p.d.lstat(st.file)
	}
	want := "[" + name + "]\n"
	buf := make([]byte, len(want)+1)
	n, _ := st.f.ReadAt(buf, 0)
	if err == nil && (policyRule(h) != "" || h.links != 1 || h.id != st.id || post.id != st.id || string(buf[:n]) != want) {
		err = &PolicyError{s.p.name(st.file), "changed after it was created"}
	}
	if err != nil {
		return stubErr(err)
	}
	return nil
}

// Release drops one reference to name's stub, deleting it with the last.
func (s *ServiceStubs) Release(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.stubs[name]; st != nil {
		if st.refs--; st.refs == 0 {
			s.drop(name, st)
		}
	}
}

// drop closes the stub's handle first: on Windows a delete waits for it.
func (s *ServiceStubs) drop(name string, st *serviceStub) {
	st.f.Close()
	s.p.d.remove(st.file, sameFile(st.id))
	delete(s.stubs, name)
}

// Shutdown deletes every stub and the instance lock; safe to repeat.
func (s *ServiceStubs) Shutdown() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, st := range s.stubs {
		s.drop(name, st)
	}
	if s.lock != nil {
		s.removeLock(s.lockName(), s.lock)
		s.lock = nil
	}
}

// removeLock deletes lock if name is still that file, and closes it. Unix
// unlinks while still locked, so no other instance can lock the file only
// to lose its name; Windows closes first, as a delete waits for the handle.
func (s *ServiceStubs) removeLock(name string, lock *os.File) {
	h, err := s.p.d.stat(lock)
	if runtime.GOOS == "windows" {
		lock.Close()
	}
	if err == nil {
		s.p.d.remove(name, sameFile(h.id))
	}
	lock.Close()
}

// Sweep deletes the stubs of instances that are gone: those whose lock it
// can take, or that have none. Only names of exactly the stub pattern are
// touched.
func (s *ServiceStubs) Sweep() {
	entries, _ := os.ReadDir(s.p.path)
	confs := map[string][]string{}
	for _, e := range entries {
		m := stubPattern.FindStringSubmatch(e.Name())
		if m == nil || m[1] == s.instance {
			continue
		}
		names := confs[m[1]] // a lock alone still names its instance
		if m[2] != ".lock" {
			names = append(names, e.Name())
		}
		confs[m[1]] = names
	}
	for inst, names := range confs {
		lockName := "pgservice-stub-" + inst + ".lock"
		var lock *os.File
		if _, err := s.p.d.lstat(lockName); err == nil {
			if lock, err = s.p.Lock(lockName, 0); err != nil {
				continue // alive, or not a lock pgMS made
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		for _, n := range names {
			s.p.d.remove(n, nil)
		}
		if lock != nil {
			s.removeLock(lockName, lock)
		}
	}
}
