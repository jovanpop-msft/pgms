package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/radix29/pgms/internal/config"
)

// The pgMS trust store's files, in the private directory.
const (
	trustStoreName  = "known_hosts"
	trustMarkerName = "known_hosts.marker"
	trustLockName   = "known_hosts.lock"
)

const (
	trustPollEvery = 2 * time.Second
	// trustWatchdog fences a tick whose refresh has not returned; equal to
	// the poll period, so the next tick runs it before starting another.
	trustWatchdog = trustPollEvery
	trustLockWait = 5 * time.Second
	trustWorkers  = 2
)

// trustFS is the private directory's file operations (*config.PrivateDir).
type trustFS interface {
	OpenPrivate(name string) (*os.File, error)
	Publish(name string, data []byte) error
	Sync(f *os.File, name string) error
	Lock(name string, wait time.Duration) (*os.File, error)
	Close() error
}

// trustStore is pgMS's host-key trust: its own store of hashed pins plus
// the user's and the system's OpenSSH known_hosts, read only.
type trustStore struct {
	dir, userPath, systemPath string

	openDir func(string) (trustFS, error)
	read    func() *trustSnap // one refresh's read of every store

	mu       sync.Mutex
	snap     *trustSnap // the last published refresh; nil: none usable
	epoch    int        // fence epoch: results of older refreshes are stale
	seq      int        // refreshes started
	pubSeq   int        // the published refresh's seq: an older one never replaces it
	fenced   bool
	workers  []*trustRefresh
	sessions map[*trustSession]bool
	poller   chan struct{} // closed to stop the running poller
	lastTick *trustRefresh
}

// trustSnap is one refresh's view of the stores, and each store file's
// state for the report.
type trustSnap struct {
	stores []storeRead
	files  map[string]string
}

func (s *trustSnap) decide(dial string, key ssh.PublicKey) error {
	return decideHostKey(s.stores, dial, key)
}

type trustRefresh struct {
	epoch    int
	seq      int
	start    time.Time
	done     chan struct{}
	finished bool
	snap     *trustSnap // nil: stale
}

// trustSession is a published SSH session pinned to its accepted key.
type trustSession struct {
	dial   string
	key    ssh.PublicKey
	retire func()
	err    error // why it was retired
}

// committedDecision is the pin a TOFU acceptance wrote.
type committedDecision struct {
	token string
	key   ssh.PublicKey
}

var errTrustStalled = errors.New("the trust store refresh did not complete")

// trustStores is the process's trust store per path set (contracts/
// trust-store.md § Change detection: one poller, snapshot and fence epoch).
var trustStores struct {
	sync.Mutex
	m map[[3]string]*trustStore
}

// newTrustStore is the process-wide store of the current user's paths.
func newTrustStore() (*trustStore, error) {
	cfg, err := os.UserConfigDir()
	if err != nil {
		return nil, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	system := "/etc/ssh/ssh_known_hosts"
	if runtime.GOOS == "windows" {
		system = filepath.Join(os.Getenv("ProgramData"), "ssh", "ssh_known_hosts")
	}
	k := [3]string{filepath.Join(cfg, "pgms"), filepath.Join(home, ".ssh", "known_hosts"), system}
	trustStores.Lock()
	defer trustStores.Unlock()
	ts := trustStores.m[k]
	if ts == nil {
		ts = newTrustStoreAt(k[0], k[1], k[2])
		if trustStores.m == nil {
			trustStores.m = map[[3]string]*trustStore{}
		}
		trustStores.m[k] = ts
	}
	return ts, nil
}

func newTrustStoreAt(dir, userPath, systemPath string) *trustStore {
	ts := &trustStore{dir: dir, userPath: userPath, systemPath: systemPath, sessions: map[*trustSession]bool{},
		openDir: func(p string) (trustFS, error) { return config.OpenPrivateDir(p) }}
	ts.read = ts.load
	return ts
}

func (ts *trustStore) storePath() string { return filepath.Join(ts.dir, trustStoreName) }

func (ts *trustStore) pgmsError(line int, err error) *SSHError {
	return storeRefusal(ReasonTrustStore, storePGMS, ts.storePath(), line, err)
}

// load reads every store, adopting a pgMS store that has no marker.
func (ts *trustStore) load() *trustSnap {
	snap := ts.loadStores()
	snap.files = ts.fileStates()
	return snap
}

func (ts *trustStore) loadStores() *trustSnap {
	d, err := ts.openDir(ts.dir)
	if err != nil {
		return ts.snapWith(storeRead{err: ts.pgmsError(0, err)})
	}
	defer d.Close()
	pg, _, _ := ts.loadPGMS(d, false)
	return ts.snapWith(pg)
}

func (ts *trustStore) snapWith(pg storeRead) *trustSnap {
	return &trustSnap{stores: []storeRead{pg, loadOpenSSH(storeUser, ts.userPath, false), loadOpenSSH(storeSystem, ts.systemPath, true)}}
}

func loadOpenSSH(store, path string, system bool) storeRead {
	data, err := config.ReadOpenSSHFile(path, system)
	if err != nil {
		return storeRead{err: storeRefusal(ReasonTrustStore, store, path, 0, err)}
	}
	db, se := parseHostDB(store, path, data)
	return storeRead{db: db, err: se}
}

// loadPGMS reads the pgMS store and its marker state. A valid store without
// marker is adopted: made durable, then the marker written, under the trust
// lock (held already when locked).
func (ts *trustStore) loadPGMS(d trustFS, locked bool) (storeRead, []byte, bool) {
	marker, err := privateExists(d, trustMarkerName)
	if err != nil {
		return storeRead{err: ts.pgmsError(0, err)}, nil, false
	}
	f, err := d.OpenPrivate(trustStoreName)
	if errors.Is(err, fs.ErrNotExist) {
		if marker {
			return storeRead{err: ts.pgmsError(0, errors.New("the store is missing but its marker exists: pins were lost"))}, nil, true
		}
		db, _ := parseHostDB(storePGMS, ts.storePath(), nil)
		return storeRead{db: db}, nil, false
	}
	if err != nil {
		return storeRead{err: ts.pgmsError(0, err)}, nil, marker
	}
	data, err := io.ReadAll(f)
	if err != nil {
		f.Close()
		return storeRead{err: ts.pgmsError(0, err)}, nil, marker
	}
	db, se := parseHostDB(storePGMS, ts.storePath(), data)
	if se != nil || marker {
		f.Close()
		return storeRead{db: db, err: se}, data, marker
	}
	if !locked {
		f.Close()
		lock, err := d.Lock(trustLockName, trustLockWait)
		if err != nil {
			return storeRead{err: ts.pgmsError(0, err)}, nil, false
		}
		defer lock.Close()
		return ts.loadPGMS(d, true)
	}
	if err := d.Sync(f, trustStoreName); err != nil {
		return storeRead{err: ts.pgmsError(0, err)}, nil, false
	}
	if err := d.Publish(trustMarkerName, nil); err != nil {
		return storeRead{err: ts.pgmsError(0, err)}, nil, false
	}
	return storeRead{db: db}, data, true
}

func privateExists(d trustFS, name string) (bool, error) {
	f, err := d.OpenPrivate(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	f.Close()
	return true, nil
}

// commitPin writes a TOFU acceptance: under the lock it reloads every
// store, re-evaluates and, still unknown, appends the hashed pin, publishes
// the store, then the marker, and reverifies.
func (ts *trustStore) commitPin(ctx context.Context, host string, port int, key ssh.PublicKey) (*committedDecision, error) {
	d, err := ts.openDir(ts.dir)
	if err != nil {
		return nil, ts.pgmsError(0, err)
	}
	defer d.Close()
	lock, err := d.Lock(trustLockName, trustLockWait)
	if err != nil {
		return nil, ts.pgmsError(0, err)
	}
	defer lock.Close()
	if err := ctx.Err(); err != nil {
		return nil, newSSHError(classifySSH(err, SSHPhaseHostKey), SSHPhaseHostKey, context.Cause(ctx))
	}
	dial, token := endpointDial(host, port), endpointToken(host, port)
	pg, data, marker := ts.loadPGMS(d, true)
	err = ts.snapWith(pg).decide(dial, key)
	if se, ok := errors.AsType[*SSHError](err); ok && se.Reason == ReasonHostUnknown {
		if len(data) > 0 && data[len(data)-1] != '\n' {
			data = append(data, '\n')
		}
		data = append(data, pinLine(token, key)+"\n"...)
		if err := d.Publish(trustStoreName, data); err != nil {
			ts.mu.Lock()
			ts.snap = nil
			ts.mu.Unlock()
			return nil, ts.pgmsError(0, err)
		}
		if !marker {
			if err := d.Publish(trustMarkerName, nil); err != nil {
				return nil, ts.pgmsError(0, err)
			}
		}
		pg, _, _ = ts.loadPGMS(d, true)
		err = ts.snapWith(pg).decide(dial, key)
	}
	if err != nil {
		return nil, err
	}
	return &committedDecision{token: token, key: key}, nil
}

// TrustHostKey commits the TOFU acceptance of o for host:port. A store
// changed meanwhile is re-evaluated: another key pinned is a mismatch.
// A retry passing o as SSHSecrets.Trusted must then present this key.
func TrustHostKey(ctx context.Context, host string, port int, o *HostKeyOffer) error {
	ts, err := newTrustStore()
	if err != nil {
		return err
	}
	o.committed, err = ts.commitPin(ctx, host, port, o.key)
	return err
}

// errTrustDecisionChanged is a Re-authorize confirmation whose endpoint's
// trust decision changed since it was shown.
var errTrustDecisionChanged = errors.New("the SSH host key trust changed since the confirmation; nothing saved")

// TrustDecision is host:port's trust decision as a Re-authorize
// confirmation shows it: each key pinned for it, its type and SHA-256
// fingerprint with its store; "" when none is (TOFU on first connect).
func TrustDecision(host string, port int) (string, error) {
	ts, err := newTrustStore()
	if err != nil {
		return "", err
	}
	return ts.loadStores().describe(endpointDial(host, port))
}

// CheckTrustDecision re-evaluates host:port's decision under the trust
// lock, tried once (busy: config.ErrLockBusy): one other than want fails.
func CheckTrustDecision(host string, port int, want string) error {
	ts, err := newTrustStore()
	if err != nil {
		return err
	}
	d, err := ts.openDir(ts.dir)
	if err != nil {
		return ts.pgmsError(0, err)
	}
	defer d.Close()
	lock, err := d.Lock(trustLockName, 0)
	if err != nil {
		return err
	}
	defer lock.Close()
	pg, _, _ := ts.loadPGMS(d, true)
	got, err := ts.snapWith(pg).describe(endpointDial(host, port))
	if err != nil {
		return err
	}
	if got != want {
		return errTrustDecisionChanged
	}
	return nil
}

func (s *trustSnap) describe(dial string) (string, error) {
	host, port, err := net.SplitHostPort(dial)
	if err != nil {
		return "", err
	}
	var out []string
	for _, st := range s.stores {
		if st.err != nil {
			return "", st.err
		}
		for _, l := range st.db.pins {
			if !l.match(host, port, knownhosts.Normalize(dial)) {
				continue
			}
			d := l.known.Key.Type() + " " + ssh.FingerprintSHA256(l.known.Key) + " in the " + st.db.store + " store"
			for _, r := range s.stores {
				if r.db == nil {
					continue
				}
				if _, ok := r.db.revoked[plainKeyBlob(l.known.Key)]; ok {
					d += ", revoked in the " + r.db.store + " store"
				}
			}
			out = append(out, d)
		}
	}
	return strings.Join(out, "; "), nil
}

// TrustStamp is a digest of the three trust stores' contents: a prompt
// shown on one stamp is stale once it differs.
func TrustStamp() string {
	ts, err := newTrustStore()
	if err != nil {
		return ""
	}
	h := sha256.New()
	for _, p := range []string{ts.storePath(), ts.userPath, ts.systemPath} {
		b, _ := os.ReadFile(p)
		fmt.Fprintf(h, "%d:", len(b))
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// tracedHostKeyCallback decides a handshake's host key on a fresh refresh;
// after a TOFU commit the key must also be the committed one. A non-nil a
// traces the decision: an accept is its hostkey line, a refusal's fields
// go on the error.
func (ts *trustStore) tracedHostKeyCallback(ctx context.Context, host string, port int, committed *committedDecision, a *sshAttempt) ssh.HostKeyCallback {
	return func(_ string, _ net.Addr, key ssh.PublicKey) error {
		if a != nil {
			// The read is the store's phase, a deadline in it the store's.
			a.enter(SSHPhaseHostKey)
			defer a.enter(SSHPhaseHandshake)
		}
		snap, err := ts.evaluate(ctx)
		if err != nil {
			return err
		}
		dial := endpointDial(host, port)
		err = snap.decide(dial, key)
		if err == nil && committed != nil && !bytes.Equal(key.Marshal(), committed.key.Marshal()) {
			err = newSSHError(ReasonHostKeyMismatch, SSHPhaseHostKey, errors.New("not the key accepted"))
		}
		if a != nil {
			fields := hostKeyFields(snap.stores, dial, key, err)
			if se, ok := errors.AsType[*SSHError](err); ok {
				// A store's error is the snapshot's, shared: traced on a copy.
				c := *se
				c.Fields = fields
				err = &c
			} else if err == nil {
				a.okIn(SSHPhaseHostKey, fields...)
			}
		}
		return err
	}
}

// evaluate is a connect's fresh refresh: a new worker, or one in flight
// for under the watchdog period; none free fails closed at once.
func (ts *trustStore) evaluate(ctx context.Context) (*trustSnap, error) {
	ts.mu.Lock()
	r := ts.startLocked()
	for i := len(ts.workers) - 1; r == nil && i >= 0; i-- {
		if w := ts.workers[i]; w.epoch == ts.epoch && time.Since(w.start) < trustWatchdog {
			r = w
		}
	}
	ts.mu.Unlock()
	if r == nil {
		return nil, newSSHError(ReasonTrustStore, SSHPhaseHostKey, errTrustStalled)
	}
	select {
	case <-r.done:
		// A newer refresh published since is the decision; a fence since
		// fails closed.
		ts.mu.Lock()
		snap := r.snap
		if ts.fenced || r.epoch != ts.epoch {
			snap = nil
		} else if ts.pubSeq > r.seq {
			snap = ts.snap
		}
		ts.mu.Unlock()
		if snap == nil {
			return nil, newSSHError(ReasonTrustStore, SSHPhaseHostKey, errTrustStalled)
		}
		return snap, nil
	case <-ctx.Done():
		// A deadline on a stalled refresh fails closed (FR-034); a cancel is
		// the caller's.
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, newSSHError(ReasonCanceled, SSHPhaseHostKey, context.Cause(ctx))
		}
		return nil, newSSHError(ReasonTrustStore, SSHPhaseHostKey, errTrustStalled)
	}
}

// startLocked starts a refresh worker if fewer than trustWorkers are alive.
func (ts *trustStore) startLocked() *trustRefresh {
	if len(ts.workers) >= trustWorkers {
		return nil
	}
	ts.seq++
	r := &trustRefresh{epoch: ts.epoch, seq: ts.seq, start: time.Now(), done: make(chan struct{})}
	ts.workers = append(ts.workers, r)
	go func() {
		snap := ts.read()
		ts.mu.Lock()
		ts.workers = slices.DeleteFunc(ts.workers, func(w *trustRefresh) bool { return w == r })
		r.finished = true
		if r.epoch == ts.epoch {
			r.snap = snap
			if r.seq > ts.pubSeq {
				ts.pubSeq = r.seq
				ts.publishLocked(snap)
			}
		}
		ts.mu.Unlock()
		close(r.done)
	}()
	return r
}

// publishLocked makes snap current, lifts the fence and retires every
// session whose decision is no longer accept.
func (ts *trustStore) publishLocked(snap *trustSnap) {
	ts.snap, ts.fenced = snap, false
	for s := range ts.sessions {
		if err := snap.decide(s.dial, s.key); err != nil {
			ts.retireLocked(s, err)
		}
	}
}

// fenceLocked retires every session and refuses new ones until a later
// refresh publishes.
func (ts *trustStore) fenceLocked() {
	ts.epoch++
	ts.fenced = true
	for s := range ts.sessions {
		ts.retireLocked(s, newSSHError(ReasonTrustStore, SSHPhaseHostKey, errTrustStalled))
	}
}

func (ts *trustStore) retireLocked(s *trustSession, err error) {
	s.err = err
	go s.retire()
	ts.removeLocked(s)
}

func (ts *trustStore) removeLocked(s *trustSession) {
	delete(ts.sessions, s)
	if len(ts.sessions) == 0 && ts.poller != nil {
		close(ts.poller)
		ts.poller, ts.lastTick = nil, nil
	}
}

// publishSession registers a session on key once the current decision
// accepts it; retire runs if a later decision does not.
func (ts *trustStore) publishSession(host string, port int, key ssh.PublicKey, retire func()) (*trustSession, error) {
	s := &trustSession{dial: endpointDial(host, port), key: key, retire: retire}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if err := ts.decideLocked(s); err != nil {
		return nil, err
	}
	ts.sessions[s] = true
	if ts.poller == nil {
		ts.poller = make(chan struct{})
		go ts.poll(ts.poller)
	}
	return s, nil
}

func (ts *trustStore) decideLocked(s *trustSession) error {
	if ts.fenced || ts.snap == nil {
		return newSSHError(ReasonTrustStore, SSHPhaseHostKey, errTrustStalled)
	}
	return ts.snap.decide(s.dial, s.key)
}

// checkOpen rechecks s at a channel open.
func (ts *trustStore) checkOpen(s *trustSession) error {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	return ts.decideLocked(s)
}

func (ts *trustStore) endSession(s *trustSession) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.sessions[s] {
		ts.removeLocked(s)
	}
}

// poll refreshes every trustPollEvery until stop closes. A tick first
// fences if the previous tick's refresh has not returned (the watchdog),
// then starts the next refresh, fencing if no worker is free.
func (ts *trustStore) poll(stop chan struct{}) {
	t := time.NewTicker(trustPollEvery)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		ts.mu.Lock()
		if ts.poller == stop {
			if r := ts.lastTick; r != nil && !r.finished && r.epoch == ts.epoch {
				ts.fenceLocked()
			}
			if ts.poller == stop {
				if ts.lastTick = ts.startLocked(); ts.lastTick == nil {
					ts.fenceLocked()
				}
			}
		}
		ts.mu.Unlock()
	}
}
