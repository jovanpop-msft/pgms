package db

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"log"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/version"
)

// sshMaxLines bounds the lines one attempt writes; the excess is dropped
// and counted, the last two slots kept for the terminal line and the
// bookkeeping line.
const sshMaxLines = 64

// sshRetainedMax is how many attempts' lines are kept in memory.
const sshRetainedMax = 32

var sshRetention struct {
	mu       sync.Mutex
	attempts []*sshAttempt
}

// sshRetained is the lines of the last sshRetainedMax attempts, oldest
// first.
func sshRetained() [][]string {
	sshRetention.mu.Lock()
	kept := slices.Clone(sshRetention.attempts)
	sshRetention.mu.Unlock()
	out := make([][]string, len(kept))
	for i, a := range kept {
		a.rec.mu.Lock()
		out[i] = slices.Clone(a.text)
		a.rec.mu.Unlock()
	}
	return out
}

// AttemptRecorder traces one Connect, Reconnect or dedicated-session open
// on an SSH route (contracts/ssh-trace.md): the operation's own attempt and
// every session connect and channel open made for it. It travels in the
// operation's context (withRecorder) to the transport. Lower layers record
// phase events and candidate failures; only the operation boundary writes
// an attempt's fail line (commit).
type AttemptRecorder struct {
	mu        sync.Mutex
	sink      func(string)
	op        *sshAttempt
	attempts  []*sshAttempt // in start order, op first
	channels  []*sshAttempt // the start log: channel attempts in DialFunc call order
	committed bool
	loginErr  *SSHError       // a terminal session login failure, returned to later dials
	dialD     time.Time       // the last DialFunc's deadline at entry
	doneAt    time.Time       // by when the operation's context ended, zero if unseen
	doneN     int             // the attempts started by doneAt
	opCtx     context.Context // the operation's context, nil for none
	lastPG    *sshAttempt     // the last channel handed to pgx for PostgreSQL
	waitAt    time.Time       // when the operation first waited on a login
}

// sshAttempt is one attempt: its id, its phase transitions and its
// candidate failures.
type sshAttempt struct {
	rec                  *AttemptRecorder
	id, kind             string
	parent, session      string
	phase                SSHPhase
	entered, ended       time.Time
	transitions          []sshTransition
	candidates           []sshCandidate
	lines, dropped       int
	reachedPG, succeeded bool
	text                 []string // the lines written
	holds, late          int      // transport work outstanding; candidates after D
	seq                  int      // its index in the recorder's attempts
	corr, cleaned        bool
	terminal             bool     // its fail line written
	sessionText          []string // an adopted session's lines, another recorder's
}

type sshTransition struct {
	phase SSHPhase
	at    time.Time
}

// sshCandidate is a failure a lower layer proposes for its attempt; the
// boundary decides which one becomes the fail line.
type sshCandidate struct {
	at     time.Time
	err    *SSHError
	fields []SSHField
}

// newAttemptRecorder starts an operation of kind (connect, reconnect)
// writing to sink, log.Print when nil, and writes its start line with env,
// the route's fields (sshStartFields).
func newAttemptRecorder(kind string, sink func(string), env ...SSHField) *AttemptRecorder {
	if sink == nil {
		sink = func(line string) { log.Print(line) }
	}
	r := &AttemptRecorder{sink: sink}
	r.op = r.start(kind, nil, env...)
	return r
}

// sshStartFields is an operation's start line fields for snap's route.
func sshStartFields(snap config.RouteSnapshot) []SSHField {
	id := snap.ID
	if len(id) > 8 {
		id = id[:8]
	}
	rt := snap.Route
	return []SSHField{
		{"pgms", version.Version},
		{"os", runtime.GOOS + "/" + runtime.GOARCH},
		{"xcrypto", xcryptoVersion()},
		{"id", id},
		{"route", rt.SSHToken},
		{"ssh_user", rt.SSHUser},
		{"auth", rt.SSHAuth},
		{"db", net.JoinHostPort(rt.DBHost, rt.DBPort)},
		{"sslmode", rt.SSLMode},
	}
}

// xcryptoVersion is golang.org/x/crypto's module version in the build.
var xcryptoVersion = sync.OnceValue(func() string {
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, d := range bi.Deps {
			if d.Path == "golang.org/x/crypto" {
				return d.Version
			}
		}
	}
	return "unknown"
})

// dialed records a DialFunc's deadline at entry, the earliest of its
// bounds; zero is none.
func (r *AttemptRecorder) dialed(d time.Time) {
	r.mu.Lock()
	r.dialD = d
	r.mu.Unlock()
}

// bind records, at a dial's entry, the operation's context op, nil for
// none: a channel closed after op ended was in progress when it did.
func (r *AttemptRecorder) bind(op context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.opCtx == nil {
		r.opCtx = op
	}
}

// endBy records that the operation's context had ended by t, r.mu held:
// the first time, the attempts started by then with it.
func (r *AttemptRecorder) endBy(t time.Time) {
	if r.doneAt.IsZero() {
		r.doneAt, r.doneN = t, len(r.attempts)
	}
}

// opEnded marks the operation's end at entry when its context has ended:
// a dial entered then — pgx's fallback after a cancel or D — starts no
// attempt in progress at it.
func (r *AttemptRecorder) opEnded() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.opCtx != nil && r.opCtx.Err() != nil {
		r.endBy(time.Now())
	}
}

// end ends a now unless already ended, r.mu held: an attempt ended after
// the operation's context was in progress when that ended.
func (a *sshAttempt) end(now time.Time) {
	if a.ended.IsZero() {
		a.ended = now
	}
	if op := a.rec.opCtx; op != nil && op.Err() != nil {
		a.rec.endBy(a.ended)
	}
}

// pgDone records that r's last PostgreSQL channel completed its startup:
// a session closed before the settle never fails pg-other.
func (r *AttemptRecorder) pgDone() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lastPG != nil {
		r.lastPG.succeeded = true
	}
}

// startedAfter reports whether a started past d: after the operation's
// context ended when that was seen — by order, the clock being too coarse
// to tell a fallback from the attempt it follows — else after d.
func (r *AttemptRecorder) startedAfter(a *sshAttempt, d time.Time) bool {
	if !r.doneAt.IsZero() {
		return a.seq >= r.doneN
	}
	return a.transitions[0].at.After(d)
}

// loginFailed is err, a session login's failure, for this operation: a
// login made for another operation is adopted as an op failure citing it.
// A terminal failure — the bastion refused the credentials or the host
// key — is kept and returned to the operation's later dials, so a fallback
// never submits the credentials again.
func (r *AttemptRecorder) loginFailed(err error) error {
	se, ok := errors.AsType[*SSHError](err)
	if !ok {
		return err
	}
	r.mu.Lock()
	own := r.has(se.AttemptID)
	r.mu.Unlock()
	if !own {
		se = r.op.adopt(se)
	}
	switch se.Reason {
	case ReasonAuthFailed, ReasonAuthUnsupported, ReasonHostUnknown, ReasonHostKeyMismatch,
		ReasonHostKeyRevoked, ReasonTrustStore, ReasonSecretMissing, ReasonUnsupported:
		r.mu.Lock()
		if r.loginErr == nil {
			r.loginErr = se
		}
		r.mu.Unlock()
	}
	return se
}

// adopt proposes se, another operation's session failure, as a's own,
// citing that session attempt.
func (a *sshAttempt) adopt(se *SSHError) *SSHError {
	e := a.failAs(se)
	text := retainedText(se.AttemptID)
	a.rec.mu.Lock()
	e.SessionAttempt = se.AttemptID
	a.session, a.sessionText = se.AttemptID, text
	a.rec.mu.Unlock()
	return e
}

// retainedText is the lines so far of the retained attempt id, nil when
// it is no longer retained.
func retainedText(id string) []string {
	sshRetention.mu.Lock()
	var b *sshAttempt
	for _, c := range sshRetention.attempts {
		if c.id == id {
			b = c
		}
	}
	sshRetention.mu.Unlock()
	if b == nil {
		return nil
	}
	b.rec.mu.Lock()
	defer b.rec.mu.Unlock()
	return slices.Clone(b.text)
}

// failAs proposes se, a typed refusal, as a's failure, keeping its fields,
// store and hint.
func (a *sshAttempt) failAs(se *SSHError) *SSHError {
	e := a.fail(se.Reason, se.Phase, se.cause, se.Fields...)
	a.rec.mu.Lock()
	defer a.rec.mu.Unlock()
	e.Store, e.StorePath, e.StoreLine, e.token, e.keyHint, e.hostKey = se.Store, se.StorePath, se.StoreLine, se.token, se.keyHint, se.hostKey
	return e
}

type recorderKey struct{}

// withRecorder carries r in ctx to the transport.
func withRecorder(ctx context.Context, r *AttemptRecorder) context.Context {
	return context.WithValue(ctx, recorderKey{}, r)
}

// recorderFrom is the recorder ctx carries, nil for none.
func recorderFrom(ctx context.Context) *AttemptRecorder {
	r, _ := ctx.Value(recorderKey{}).(*AttemptRecorder)
	return r
}

// start registers a new attempt of kind (connect, redial, channel) made
// for the operation, on session for a channel, and writes its start line.
func (r *AttemptRecorder) start(kind string, session *sshAttempt, fields ...SSHField) *sshAttempt {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	a := &sshAttempt{rec: r, id: r.newID(), kind: kind, phase: SSHPhaseStart, entered: now}
	head := []SSHField{{"kind", kind}}
	if r.op != nil {
		a.parent = r.op.id
		head = append(head, SSHField{"parent", a.parent})
	}
	if session != nil {
		a.session = session.id
		head = append(head, SSHField{"session", a.session})
	}
	a.write(SSHPhaseStart, "ok", 0, "", append(head, fields...))
	switch {
	case r.op == nil:
		a.phase = SSHPhaseWait
	case kind == "channel":
		a.phase = SSHPhaseChannel
	default:
		a.phase = SSHPhaseTCP
	}
	a.transitions = []sshTransition{{a.phase, now}}
	a.seq = len(r.attempts)
	r.attempts = append(r.attempts, a)
	if kind == "channel" {
		r.channels = append(r.channels, a)
	}
	sshRetention.mu.Lock()
	sshRetention.attempts = append(sshRetention.attempts, a)
	if n := len(sshRetention.attempts); n > sshRetainedMax {
		sshRetention.attempts = slices.Clone(sshRetention.attempts[n-sshRetainedMax:])
	}
	sshRetention.mu.Unlock()
	return a
}

// newID is 8 random lower-case hex digits, unused in r.
func (r *AttemptRecorder) newID() string {
	for {
		var b [4]byte
		rand.Read(b[:])
		id := hex.EncodeToString(b[:])
		if !r.has(id) {
			return id
		}
	}
}

func (r *AttemptRecorder) has(id string) bool {
	for _, a := range r.attempts {
		if a.id == id {
			return true
		}
	}
	return false
}

// ok writes the current phase's ok line.
func (a *sshAttempt) ok(fields ...SSHField) {
	a.rec.mu.Lock()
	defer a.rec.mu.Unlock()
	a.write(a.phase, "ok", time.Since(a.entered), "", fields)
}

// okIn writes an ok line of phase inside the current one: the host-key
// verification within the handshake.
func (a *sshAttempt) okIn(phase SSHPhase, fields ...SSHField) {
	a.rec.mu.Lock()
	defer a.rec.mu.Unlock()
	a.write(phase, "ok", time.Since(a.entered), "", fields)
}

// enter moves a to phase.
func (a *sshAttempt) enter(phase SSHPhase) {
	a.rec.mu.Lock()
	defer a.rec.mu.Unlock()
	a.phase, a.entered = phase, time.Now()
	a.transitions = append(a.transitions, sshTransition{phase, a.entered})
}

// handoff records that a's channel was handed to pgx: PostgreSQL startup,
// TLS included, is its pg phase.
func (a *sshAttempt) handoff() {
	a.enter(SSHPhasePG)
	a.rec.mu.Lock()
	a.reachedPG = true
	a.rec.mu.Unlock()
}

// done records that a session connect succeeded.
func (a *sshAttempt) done() {
	a.rec.mu.Lock()
	a.succeeded = true
	a.rec.mu.Unlock()
}

// event writes a session bookkeeping line on a: a keep-alive, retire or
// redial event.
func (a *sshAttempt) event(fields ...SSHField) {
	a.rec.mu.Lock()
	defer a.rec.mu.Unlock()
	a.write(SSHPhaseSession, "ok", time.Since(a.transitions[0].at), "", fields)
}

// hold marks transport work of a outstanding: its cleanup line waits for
// unhold, up to sshCleanupDeadline after the commit.
func (a *sshAttempt) hold() {
	a.rec.mu.Lock()
	a.holds++
	a.rec.mu.Unlock()
}

// unhold ends work hold marked, with the failure it settled with, if any:
// a candidate before the commit, a late one after.
func (a *sshAttempt) unhold(e *SSHError) {
	a.rec.mu.Lock()
	defer a.rec.mu.Unlock()
	if e != nil {
		e.AttemptID, e.ParentAttempt, e.SessionAttempt = a.id, a.parent, a.session
	}
	if e != nil && a.rec.committed {
		a.late++
	} else if e != nil {
		a.candidates = append(a.candidates, sshCandidate{time.Now(), e, e.Fields})
	}
	if a.holds--; a.rec.committed && a.holds == 0 {
		a.cleanup()
	}
}

// cleanup writes a's cleanup line once, r.mu held: dropped, late and corr
// when any is set.
func (a *sshAttempt) cleanup() {
	if a.cleaned {
		return
	}
	a.cleaned = true
	var fields []SSHField
	if a.late > 0 || a.corr {
		fields = append(fields, SSHField{"event", "cleanup"})
	}
	if a.dropped > 0 {
		fields = append(fields, SSHField{"dropped", strconv.Itoa(a.dropped)})
	}
	if a.late > 0 {
		fields = append(fields, SSHField{"late", strconv.Itoa(a.late)})
	}
	if a.corr {
		fields = append(fields, SSHField{"corr", "mismatch"})
	}
	if len(fields) > 0 {
		a.bookkeep(time.Since(a.transitions[0].at), fields...)
	}
}

// fail proposes reason in phase as a's failure, ends a and returns the
// provisional error for the layer to return. The fields are traced on the
// fail line if the boundary commits this candidate.
func (a *sshAttempt) fail(reason string, phase SSHPhase, cause error, fields ...SSHField) *SSHError {
	e := newSSHError(reason, phase, cause)
	e.AttemptID, e.ParentAttempt, e.SessionAttempt = a.id, a.parent, a.session
	e.Fields = fields
	a.rec.mu.Lock()
	defer a.rec.mu.Unlock()
	now := time.Now()
	a.candidates = append(a.candidates, sshCandidate{now, e, fields})
	a.end(now)
	if a.rec.committed {
		// Started after the commit: no boundary writes its fail line.
		a.write(phase, "fail", time.Since(a.entered), reason, fields)
	}
	return e
}

// commit is the operation boundary: once, it writes the fail line of every
// failed attempt and returns err as the final SSHError, its report frozen,
// nil when err is nil. The reported attempt is the one whose candidate err
// carries; for a PostgreSQL startup failure the last channel handed to
// pgx; for a deadline (at deadline, now when zero) or a cancellation the
// attempt in progress then, or the operation itself in phase wait. Any
// other attempt that did not succeed fails with its earliest candidate,
// pg-other once handed to pgx, else canceled — ssh-timeout when one still
// in progress outlived the passed deadline of a non-deadline error (D143).
// Under a deadline a candidate after it is late: discarded and counted on
// the cleanup line.
func (r *AttemptRecorder) commit(err error, deadline time.Time) *SSHError {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.committed {
		return nil
	}
	r.committed = true
	r.opCtx = nil
	var final *SSHError
	var reported *sshAttempt
	var identity *sshCandidate
	timed := err != nil && (isSSHDeadline(terminalBranch(err)) || errors.Is(terminalBranch(err), context.Canceled))
	if timed {
		// The terminal attempt's deadline: the earliest bound, pgx's
		// connect timeout included, of the last dial.
		if deadline.IsZero() || !r.dialD.IsZero() && r.dialD.Before(deadline) {
			deadline = r.dialD
		}
		if !r.doneAt.IsZero() && (deadline.IsZero() || r.doneAt.Before(deadline)) {
			deadline = r.doneAt
		}
		if deadline.IsZero() || deadline.After(time.Now()) {
			deadline = time.Now()
		}
	}
	if err != nil {
		var fields []SSHField
		reported, final, fields, identity = r.classify(err, deadline)
		reported.write(final.Phase, "fail", time.Since(reported.entered), final.Reason, fields)
	}
	for _, a := range r.attempts {
		if timed {
			kept := a.candidates[:0]
			for i := range a.candidates {
				if c := &a.candidates[i]; c.at.After(deadline) && c.err != identity.errOrNil() {
					a.late++
				} else {
					kept = append(kept, *c)
				}
			}
			a.candidates = kept
		}
		if a == reported || a == r.op || a.succeeded {
			continue
		}
		if a.reachedPG {
			if err != nil || !a.ended.IsZero() {
				a.write(SSHPhasePG, "fail", time.Since(a.entered), ReasonPGOther, nil)
			}
			continue
		}
		if len(a.candidates) > 0 {
			c := a.candidates[0]
			a.write(c.err.Phase, "fail", time.Since(a.entered), c.err.Reason, c.fields)
		} else if err != nil || a.ended.IsZero() {
			// Under a non-deadline error committed past the operation's
			// deadline, one still in progress was ended by that deadline,
			// though its own fail has not arrived yet (D143).
			reason := ReasonCanceled
			if !timed && !deadline.IsZero() && !deadline.After(time.Now()) && a.ended.IsZero() {
				reason = classifySSH(context.DeadlineExceeded, a.phase)
			}
			a.write(a.phase, "fail", time.Since(a.entered), reason, nil)
		}
	}
	for _, a := range r.attempts {
		if a.holds == 0 {
			a.cleanup()
		} else {
			time.AfterFunc(sshCleanupDeadline, func() {
				r.mu.Lock()
				a.cleanup()
				r.mu.Unlock()
			})
		}
	}
	if final != nil {
		final = final.publish(r.report(reported))
	}
	return final
}

func (c *sshCandidate) errOrNil() *SSHError {
	if c == nil {
		return nil
	}
	return c.err
}

// report is the diagnostics report of a failing, r.mu held
// (contracts/ssh-trace.md § Report).
func (r *AttemptRecorder) report(a *sshAttempt) []string {
	out := []string{
		"pgMS SSH diagnostics — attempt " + a.id + " — " + time.Now().Format(time.RFC3339),
		"env: pgms=" + sshValue(version.Version) + " go=" + runtime.Version() + " os=" + runtime.GOOS + "/" + runtime.GOARCH + " osver=unknown",
	}
	if ts, err := newTrustStore(); err == nil {
		// The last refresh's file states: the report reads no file.
		ts.mu.Lock()
		var files map[string]string
		if ts.snap != nil {
			files = ts.snap.files
		}
		ts.mu.Unlock()
		home, _ := os.UserHomeDir()
		for _, st := range []struct{ name, path string }{{storePGMS, ts.storePath()}, {storeUser, ts.userPath}, {storeSystem, ts.systemPath}} {
			state := files[st.name]
			if state == "" {
				state = "exists=unknown perm=unknown"
				if st.name == storePGMS {
					state += " marker=unknown"
				}
			}
			out = append(out, "env: store."+st.name+"="+sshValue(tildePath(st.path, home))+" "+state)
		}
	}
	sock := "unset"
	if os.Getenv("SSH_AUTH_SOCK") != "" {
		sock = "set"
	}
	parent, session := a.parent, a.session
	if parent == "" {
		parent = "-"
	}
	if session == "" {
		session = "-"
	}
	out = append(out, "env: agent_sock="+sock, "env: attempt="+a.id+" parent="+parent+" session="+session)
	seen := map[string]bool{}
	for _, id := range []string{a.parent, a.session, a.id} {
		for _, b := range r.attempts {
			if b.id == id && !seen[id] {
				seen[id] = true
				out = append(out, b.text...)
			}
		}
		if id != "" && id == a.session && !seen[id] {
			seen[id] = true
			out = append(out, a.sessionText...)
		}
	}
	return out
}

// tildePath is p with a leading home directory written ~.
func tildePath(p, home string) string {
	if home != "" {
		if rel, err := filepath.Rel(home, p); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.Join("~", rel)
		}
	}
	return p
}

// fileStates is each store file's report state, read by a refresh.
func (ts *trustStore) fileStates() map[string]string {
	_, err := os.Lstat(filepath.Join(ts.dir, trustMarkerName))
	return map[string]string{
		storePGMS:   ts.fileState(storePGMS, ts.storePath()) + " marker=" + map[bool]string{true: "present", false: "absent"}[err == nil],
		storeUser:   ts.fileState(storeUser, ts.userPath),
		storeSystem: ts.fileState(storeSystem, ts.systemPath),
	}
}

// fileState is a store file's exists and perm fields, perm the file
// policy's verdict on reading it.
func (ts *trustStore) fileState(store, p string) string {
	exists := "no"
	if _, err := os.Lstat(p); err == nil {
		exists = "yes"
	}
	var err error
	switch store {
	case storePGMS:
		if _, derr := os.Lstat(ts.dir); derr == nil {
			var d trustFS
			if d, err = ts.openDir(ts.dir); err == nil {
				var f *os.File
				if f, err = d.OpenPrivate(trustStoreName); err == nil {
					f.Close()
				} else if errors.Is(err, fs.ErrNotExist) {
					err = nil
				}
				d.Close()
			}
		}
	default:
		_, err = config.ReadOpenSSHFile(p, store == storeSystem)
	}
	perm := "ok"
	if err != nil {
		perm = "problem"
	}
	return "exists=" + exists + " perm=" + perm
}

// terminalBranch is err's branch of its last attempt: at each joined error,
// pgx's ConnectError over its fallbacks, the last element.
func terminalBranch(err error) error {
	branch := err
	for e := err; e != nil; {
		if m, ok := e.(interface{ Unwrap() []error }); ok {
			errs := m.Unwrap()
			if len(errs) == 0 {
				break
			}
			branch = errs[len(errs)-1]
			e = branch
			continue
		}
		e = errors.Unwrap(e)
	}
	return branch
}

// classify picks the reported attempt and builds the final error from
// err's terminal branch, never from an earlier attempt's error.
func (r *AttemptRecorder) classify(err error, deadline time.Time) (*sshAttempt, *SSHError, []SSHField, *sshCandidate) {
	branch := terminalBranch(err)
	timed := isSSHDeadline(branch) || errors.Is(branch, context.Canceled)
	if se, ok := errors.AsType[*SSHError](branch); ok {
		for _, a := range r.attempts {
			for i, c := range a.candidates {
				if c.err == se && timed && r.startedAfter(a, deadline) {
					// An attempt started past D — pgx's fallback dialled
					// with the expired context — is classified by its cause.
					branch = SSHCause(branch)
				}
				if c.err == se && !(timed && r.startedAfter(a, deadline)) {
					// The start log wins over the error id (D151): the
					// last channel is reported, on its own candidate.
					if a.kind != "channel" {
						return a, se, c.fields, &a.candidates[i]
					}
					last := r.channels[len(r.channels)-1]
					if a.corr = a != last; a.corr && len(last.candidates) > 0 && !(timed && last.candidates[0].at.After(deadline)) {
						a.corr, last.corr = false, true
						c := &last.candidates[0]
						return last, c.err, c.fields, c
					}
					return a, se, c.fields, &a.candidates[i]
				}
			}
		}
	}
	var a *sshAttempt
	var phase SSHPhase
	var reason string
	var fields []SSHField
	switch {
	case timed:
		a, phase = r.inProgress(deadline)
		reason = classifySSH(branch, phase)
		if reason == ReasonTimeout && phase == SSHPhaseHostKey {
			// A login's trust read, before the TCP or in the host-key callback (D151).
			reason = ReasonTrustStore
		}
		if a == r.op && reason == ReasonTimeout && !r.waitAt.IsZero() {
			kind := "connect"
			if errors.Is(SSHCause(branch), errSSHBudget) {
				kind = "budget"
			}
			fields = []SSHField{{"waited_ms", strconv.FormatInt(deadline.Sub(r.waitAt).Milliseconds(), 10)}, {"deadline", kind}}
		}
	default:
		for _, c := range r.channels {
			if c.reachedPG || a == nil || !a.reachedPG {
				a = c
			}
		}
		if a == nil {
			a = r.op
		}
		phase, reason = a.phase, ReasonPGOther
		if a.reachedPG {
			phase = SSHPhasePG
			reason, fields = pgReason(branch)
		}
	}
	e := newSSHError(reason, phase, err)
	e.AttemptID, e.ParentAttempt, e.SessionAttempt = a.id, a.parent, a.session
	e.Fields = fields
	return a, e, fields, nil
}

// inProgress is the attempt in progress at d — started by then and not
// ended by then, the last started — and its phase then; none is the
// operation in phase wait.
func (r *AttemptRecorder) inProgress(d time.Time) (*sshAttempt, SSHPhase) {
	for i := len(r.attempts) - 1; i > 0; i-- {
		a := r.attempts[i]
		if r.startedAfter(a, d) || !a.ended.IsZero() && a.ended.Before(d) || a.succeeded {
			continue
		}
		phase := a.transitions[0].phase
		for _, t := range a.transitions {
			if !t.at.After(d) {
				phase = t.phase
			}
		}
		return a, phase
	}
	return r.op, SSHPhaseWait
}

// write sends one line of a to the sink, r.mu held. Past the cap a line is
// dropped and counted; the last two slots are the terminal line's and the
// bookkeeping line's.
func (a *sshAttempt) write(phase SSHPhase, result string, dur time.Duration, reason string, fields []SSHField) {
	// Past its terminal line only bookkeeping: a login outliving the
	// commit writes no phase line.
	if a.terminal && phase != SSHPhaseSession {
		return
	}
	if result == "fail" {
		a.terminal = true
	}
	limit := sshMaxLines - 2
	if result == "fail" {
		limit++
	}
	a.emit(limit, phase, result, dur, reason, fields)
}

// bookkeep writes a session bookkeeping line in the last slot, r.mu held.
func (a *sshAttempt) bookkeep(dur time.Duration, fields ...SSHField) {
	a.emit(sshMaxLines, SSHPhaseSession, "ok", dur, "", fields)
}

func (a *sshAttempt) emit(limit int, phase SSHPhase, result string, dur time.Duration, reason string, fields []SSHField) {
	if a.lines >= limit {
		a.dropped++
		return
	}
	a.lines++
	var b strings.Builder
	b.WriteString("ssh: attempt=" + a.id + " phase=" + string(phase) + " result=" + result +
		" dur_ms=" + strconv.FormatInt(dur.Milliseconds(), 10))
	if reason != "" {
		b.WriteString(" reason=" + reason)
	}
	for _, f := range fields {
		if f.Value != "" {
			b.WriteString(" " + f.Key + "=" + sshValue(f.Value))
		}
	}
	a.text = append(a.text, b.String())
	a.rec.sink(b.String())
}
