package db

// The tunnel manager: SSH sessions shared by key, their generations,
// owners' leases, and the pooled dial pgx calls (data-model §4, D19, D102,
// D105).

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
	"golang.org/x/crypto/ssh"
)

// sshTraceSink receives the SSH trace lines; nil is the log.
var sshTraceSink func(string)

// sshStubs are the process's service stubs, in the config directory opened
// at the first route that needs one; a failed open is retried at the next.
var sshStubs serviceStubRefs = &lazyStubs{}

type lazyStubs struct {
	mu    sync.Mutex
	dir   *config.PrivateDir
	stubs *config.ServiceStubs
}

func (s *lazyStubs) Acquire(name string) (string, error) {
	s.mu.Lock()
	if s.stubs == nil && name != "" {
		p, err := config.OpenPrivateDir(config.ConfigDir())
		if err != nil {
			s.mu.Unlock()
			return "", fmt.Errorf("%w: %v", config.ErrServiceStub, err)
		}
		s.dir, s.stubs = p, config.NewServiceStubs(p)
		s.stubs.Sweep()
	}
	stubs := s.stubs
	s.mu.Unlock()
	if stubs == nil {
		return "", nil
	}
	return stubs.Acquire(name)
}

// CloseServiceStubs removes the process's service stubs and closes their
// directory; the next route that needs one opens it again.
func CloseServiceStubs() {
	s, ok := sshStubs.(*lazyStubs)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stubs != nil {
		s.stubs.Shutdown()
		s.dir.Close()
		s.dir, s.stubs = nil, nil
	}
}

func (s *lazyStubs) Release(name string) {
	s.mu.Lock()
	stubs := s.stubs
	s.mu.Unlock()
	if stubs != nil {
		stubs.Release(name)
	}
}

// sshSessionKey is what an SSH session is shared by: the bastion, the user,
// the method and the credential's group — the record (and key file), so an
// agent session is never shared across records (data-model §9) — and the
// password's print, so a password other than the session's logs in anew.
type sshSessionKey struct {
	token, user string
	auth        config.SSHAuth
	group       string
	secret      [sha256.Size]byte
}

// sshSecretKey keys passwordPrint: random per process, so a print is
// never comparable across processes nor stored.
var sshSecretKey = func() []byte {
	k := make([]byte, sha256.Size)
	rand.Read(k)
	return k
}()

// passwordPrint is the keyed hash of creds' password, zero for none.
func passwordPrint(creds *sshCredentials) (p [sha256.Size]byte) {
	if creds == nil || creds.password == nil {
		return p
	}
	m := hmac.New(sha256.New, sshSecretKey)
	m.Write(creds.password())
	m.Sum(p[:0])
	return p
}

func sessionKeyOf(snap config.RouteSnapshot) sshSessionKey {
	r := snap.Route
	return sshSessionKey{token: r.SSHToken, user: r.SSHUser, auth: config.SSHAuth(r.SSHAuth), group: snap.ID + "\x00" + r.KeyFile}
}

// tunnelManager holds the live SSH sessions.
type tunnelManager struct {
	mu       sync.Mutex
	sessions map[sshSessionKey]*sshSession
}

var tunnels = &tunnelManager{sessions: map[sshSessionKey]*sshSession{}}

// acquire is a lease on snap's session, connected on first use with
// creds; budget bounds a connect with no deadline of its own.
func (m *tunnelManager) acquire(snap config.RouteSnapshot, s *config.SSHSettings, creds *sshCredentials, budget time.Duration) *sshLease {
	k := sessionKeyOf(snap)
	k.secret = passwordPrint(creds)
	m.mu.Lock()
	defer m.mu.Unlock()
	if sess := m.sessions[k]; sess != nil {
		if l := sess.lease(snap, budget); l != nil {
			return l
		}
	}
	sess := &sshSession{connect: sshConnector(*s, creds), forget: func(sess *sshSession) {
		m.mu.Lock()
		if m.sessions[k] == sess {
			delete(m.sessions, k)
		}
		m.mu.Unlock()
	}}
	m.sessions[k] = sess
	return sess.lease(snap, budget)
}

// sshSession is one bastion login and its current generation.
type sshSession struct {
	connect func(ctx context.Context, r *AttemptRecorder, deadline time.Time) (*sshGen, error)
	forget  func(*sshSession)

	mu        sync.Mutex
	cur       *sshGen
	flight    *sshFlight
	backoff   time.Duration // after a failed login, the next one's wait
	nextLogin time.Time     // no login starts before
	leases    int
	closed    bool               // the last lease is released: no new one
	ctx       context.Context    // a login's; cancelled at the close
	stop      context.CancelFunc // cancels ctx
}

// sshFlight is a session login in progress, shared by its waiters.
type sshFlight struct {
	done chan struct{}
	g    *sshGen
	err  error
}

const (
	sshKeepAliveInterval = 30 * time.Second
	sshKeepAliveTimeout  = 15 * time.Second
	sshBackoffMax        = 30 * time.Second
)

// sshGen is one SSH connection of a session.
type sshGen struct {
	id      uint64
	set     *channelSet
	attempt *sshAttempt  // the session connect, for channel lines
	check   func() error // the trust recheck at each open
	close   func()
	done    chan struct{} // closed at the retire
}

var sshGenIDs atomic.Uint64

func newSSHGen(o channelOpener) *sshGen {
	g := &sshGen{id: sshGenIDs.Add(1), done: make(chan struct{})}
	g.set = newChannelSet(o, g.id, func() {
		close(g.done)
		if g.close != nil {
			g.close()
		}
	})
	g.set.traceRetire = func(cause string) {
		if a := g.attempt; a != nil {
			a.event(SSHField{"event", "retire"}, SSHField{"cause", cause}, SSHField{"gen", strconv.FormatUint(g.id, 10)})
		}
	}
	return g
}

func (g *sshGen) retire() bool { return g.set.retire() }

// keepAlive sends c a keepalive@openssh.com every sshKeepAliveInterval
// and retires g when one is not answered within sshKeepAliveTimeout.
func (g *sshGen) keepAlive(c interface {
	SendRequest(name string, wantReply bool, payload []byte) (bool, []byte, error)
}) {
	t := time.NewTimer(sshKeepAliveInterval)
	defer t.Stop()
	for {
		select {
		case <-g.done:
			return
		case <-t.C:
		}
		reply := make(chan error, 1)
		go func() {
			_, _, err := c.SendRequest("keepalive@openssh.com", true, nil)
			reply <- err
		}()
		t.Reset(sshKeepAliveTimeout)
		var err error
		select {
		case <-g.done:
			return
		case err = <-reply:
		case <-t.C:
			err = context.DeadlineExceeded
		}
		if err != nil {
			// Only an unanswered keep-alive is a miss; a failed send is the
			// transport's loss. Either is traced only if it retired g.
			if err != context.DeadlineExceeded {
				g.set.retireFor("transport")
			} else if a := g.attempt; g.retire() && a != nil {
				gen := SSHField{"gen", strconv.FormatUint(g.id, 10)}
				a.event(SSHField{"event", "keepalive-miss"}, gen)
				a.event(SSHField{"event", "retire"}, SSHField{"cause", "keepalive"}, gen)
			}
			return
		}
		if !t.Stop() {
			select {
			case <-t.C:
			default:
			}
		}
		t.Reset(sshKeepAliveInterval)
	}
}

// current is the live generation, else the result of the session's one
// login in flight, started when there is none. The login waits out the
// failure backoff, then runs on the session's context bounded by the
// transport budget, never by a caller's; every waiter, its starter
// included, returns when its ctx ends, the attempt then in progress
// resolved at the commit. A waiter on another operation's login adopts its
// failure; a terminal login failure ends the operation's later dials at
// once. A closed session starts no login.
func (s *sshSession) current(ctx context.Context, r *AttemptRecorder, budget time.Duration) (*sshGen, error) {
	r.mu.Lock()
	terminal := r.loginErr
	r.mu.Unlock()
	if terminal != nil {
		return nil, terminal
	}
	s.mu.Lock()
	if s.cur != nil && !s.cur.set.isRetired() {
		g := s.cur
		s.mu.Unlock()
		return g, nil
	}
	if s.closed {
		s.mu.Unlock()
		return nil, r.op.fail(ReasonCanceled, SSHPhaseWait, errOwnerClosed)
	}
	f := s.flight
	if f == nil {
		f = &sshFlight{done: make(chan struct{})}
		s.flight = f
		if s.ctx == nil {
			s.ctx, s.stop = context.WithCancel(context.Background())
		}
		lctx := s.ctx
		wait := max(time.Until(s.nextLogin), 0)
		if s.cur != nil {
			backoff := ""
			if wait > 0 {
				backoff = strconv.FormatInt(wait.Milliseconds(), 10)
			}
			r.op.event(SSHField{"event", "redial"}, SSHField{"gen", strconv.FormatUint(s.cur.id, 10)}, SSHField{"backoff_ms", backoff})
			lctx = context.WithValue(lctx, redialKey{}, true)
		}
		go s.login(lctx, r, f, wait, budget)
	}
	s.mu.Unlock()
	r.mu.Lock()
	if r.waitAt.IsZero() {
		r.waitAt = time.Now()
	}
	r.mu.Unlock()
	select {
	case <-f.done:
		if f.err != nil {
			return nil, r.loginFailed(f.err)
		}
		return f.g, nil
	case <-ctx.Done():
		cause := context.Cause(ctx)
		return nil, newSSHError(classifySSH(cause, SSHPhaseWait), SSHPhaseWait, cause)
	}
}

// redialKey marks a login's context as a redial of a retired generation.
type redialKey struct{}

// sessionKind is a session connect's start kind: connect, or redial.
func sessionKind(ctx context.Context) string {
	if ctx.Value(redialKey{}) != nil {
		return "redial"
	}
	return "connect"
}

// login runs f after wait, within budget from then, and publishes its
// result.
func (s *sshSession) login(ctx context.Context, r *AttemptRecorder, f *sshFlight, wait, budget time.Duration) {
	t := time.NewTimer(wait)
	defer t.Stop()
	tried := false
	select {
	case <-ctx.Done():
		f.err = r.op.fail(ReasonCanceled, SSHPhaseWait, errOwnerClosed)
	case <-t.C:
		tried = true
		deadline := time.Now().Add(budget)
		lctx, cancel := context.WithDeadline(ctx, deadline)
		f.g, f.err = s.connect(lctx, r, deadline)
		cancel()
	}
	s.mu.Lock()
	s.flight = nil
	switch {
	case f.err == nil:
		if s.leases == 0 {
			f.g.retire()
		}
		s.cur, s.backoff = f.g, 0
	case tried:
		s.backoff = min(max(2*s.backoff, time.Second), sshBackoffMax)
		s.nextLogin = time.Now().Add(s.backoff)
	}
	s.mu.Unlock()
	close(f.done)
}

// generation is the live generation id, nil when it is not current.
func (s *sshSession) generation(id uint64) *sshGen {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur == nil || s.cur.id != id || s.cur.set.isRetired() {
		return nil
	}
	return s.cur
}

// lease is a new owner's lease, nil once the session is closed.
func (s *sshSession) lease(snap config.RouteSnapshot, budget time.Duration) *sshLease {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.leases++
	s.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	return &sshLease{s: s, snap: snap, dest: net.JoinHostPort(snap.Route.DBHost, snap.Route.DBPort), budget: budget, owner: ctx, cancel: cancel}
}

// sshLease is one owner's use of a session: its route's destination and
// its lifetime. The last release closes the session.
type sshLease struct {
	s      *sshSession
	snap   config.RouteSnapshot
	dest   string
	budget time.Duration
	owner  context.Context
	cancel context.CancelFunc
	once   sync.Once
	fenced atomic.Bool
	handed atomic.Pointer[sshAttempt] // the last channel attempt handed to pgx

	mu       sync.Mutex
	cleanups []<-chan struct{} // pools pgmo discarded, still closing
}

// addCleanup makes the owner's close wait for done.
func (l *sshLease) addCleanup(done <-chan struct{}) {
	l.mu.Lock()
	l.cleanups = append(l.cleanups, done)
	l.mu.Unlock()
}

// ownerClose is the owner's close (data-model §10): fenced at once — no
// new dial, the owner context cancelled — then closePools and the
// discarded pools' cleanups drained in a worker, and the lease released
// and after run once, when they end or at sshCleanupDeadline, whichever is
// first; the release aborts the owner's adapters.
func (l *sshLease) ownerClose(closePools, after func()) {
	l.fenced.Store(true)
	l.cancel()
	end := trackCleanup()
	rel := sync.OnceFunc(func() {
		l.release()
		after()
		end()
	})
	t := time.AfterFunc(sshCleanupDeadline, rel)
	go func() {
		closePools()
		l.mu.Lock()
		pending := l.cleanups
		l.mu.Unlock()
		for _, done := range pending {
			<-done
		}
		if t.Stop() {
			rel()
		}
	}()
}

func (l *sshLease) release() {
	l.once.Do(func() {
		l.cancel()
		s := l.s
		s.mu.Lock()
		s.leases--
		g, last := s.cur, s.leases == 0
		if last {
			s.cur, s.closed = nil, true
			if s.stop != nil {
				s.stop()
			}
		}
		s.mu.Unlock()
		if g != nil {
			g.set.abortOwned(l, errOwnerClosed)
		}
		if last {
			if s.forget != nil {
				s.forget(s)
			}
			if g != nil {
				g.retire()
			}
		}
	})
}

type opKey struct{}

// lookup is pgx's LookupFunc on an SSH route: names are the bastion's to
// resolve.
func sshLookup(_ context.Context, host string) ([]string, error) { return []string{host}, nil }

// dial is pgx's DialFunc on an SSH route: a channel to the route's own
// destination, or for a cancel to its originating generation's; never a
// direct dial. It is bounded by the connect operation and the owner as
// well as by ctx. A dial outside any operation — a pool's own, after the
// connect — is an operation of its own, committed here.
func (l *sshLease) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	if r := recorderFrom(ctx); r != nil {
		return l.dialFor(ctx, r, network, addr)
	}
	r := newAttemptRecorder("connect", sshTraceSink, sshStartFields(l.snap)...)
	c, err := l.dialFor(withRecorder(ctx, r), r, network, addr)
	se := r.commit(err, time.Time{})
	if tr, ok := errors.AsType[*TunnelRetiredError](SSHCause(err)); ok && network == "pgms-ssh" {
		// A cancel to a retired generation, traced: the raw error is
		// pgx's cue for its fallback.
		return nil, tr
	}
	if se != nil {
		return nil, se
	}
	return c, err
}

func (l *sshLease) dialFor(ctx context.Context, r *AttemptRecorder, network, addr string) (net.Conn, error) {
	if l.fenced.Load() {
		return nil, r.op.fail(ReasonCanceled, SSHPhaseChannel, errOwnerClosed)
	}
	var cancels []func() bool
	ctx, cancel := context.WithCancelCause(ctx)
	defer func() {
		for _, stop := range cancels {
			stop()
		}
		cancel(nil)
	}()
	for _, c := range []context.Context{l.owner, opFrom(ctx)} {
		if c == nil {
			continue
		}
		cancels = append(cancels, context.AfterFunc(c, func() { cancel(context.Cause(c)) }))
	}
	ctx, stop := context.WithDeadlineCause(ctx, time.Now().Add(l.budget), errSSHBudget)
	defer stop()
	deadline, _ := ctx.Deadline()
	r.dialed(deadline)
	r.bind(opFrom(ctx))
	r.opEnded()
	var g *sshGen
	switch network {
	case "pgms-ssh":
		gen, dest, _ := strings.Cut(addr, "/")
		id, _ := strconv.ParseUint(gen, 10, 64)
		if dest != l.dest {
			return nil, r.op.fail(ReasonRouteNotAuthorized, SSHPhaseChannel, errors.New("ssh: cancel to another destination"))
		}
		if g = l.s.generation(id); g == nil {
			return nil, r.op.fail(ReasonChannelRefused, SSHPhaseChannel, &TunnelRetiredError{Gen: id})
		}
		c, _, err := l.open(ctx, r, g)
		return c, err
	case "tcp":
		if addr != l.dest {
			return nil, r.op.fail(ReasonRouteNotAuthorized, SSHPhaseChannel, errors.New("ssh: destination not the route's"))
		}
	default:
		return nil, r.op.fail(ReasonRouteNotAuthorized, SSHPhaseChannel, errors.New("ssh: network "+network+" not tunnelled"))
	}
	// A generation retired while its channel opened is redialled once.
	for try := 0; ; try++ {
		var err error
		if g, err = l.s.current(ctx, r, l.budget); err != nil {
			return nil, err
		}
		c, retired, err := l.open(ctx, r, g)
		if tc, ok := c.(*tunnelConn); ok && err == nil {
			// A PostgreSQL channel, never a cancel's: SSHSessionError's.
			l.handed.Store(tc.att)
			r.mu.Lock()
			r.lastPG = tc.att
			r.mu.Unlock()
		}
		if !retired || try > 0 || ctx.Err() != nil {
			return c, err
		}
	}
}

// open is a channel attempt on g to the route's destination; retired
// reports that g was retired before the channel opened.
func (l *sshLease) open(ctx context.Context, r *AttemptRecorder, g *sshGen) (net.Conn, bool, error) {
	active, pending, closing := g.set.counts()
	a := r.start("channel", g.attempt, SSHField{"gen", strconv.FormatUint(g.id, 10)},
		SSHField{"slots", strconv.Itoa(active) + "/" + strconv.Itoa(pending) + "/" + strconv.Itoa(closing)})
	if g.check != nil {
		if err := g.check(); err != nil {
			g.retire()
			if se, ok := errors.AsType[*SSHError](err); ok {
				return nil, false, a.failAs(se)
			}
			return nil, false, a.fail(ReasonTrustStore, SSHPhaseHostKey, err)
		}
	}
	if ctx.Err() != nil {
		cause := context.Cause(ctx)
		return nil, false, a.fail(classifySSH(cause, SSHPhaseChannel), SSHPhaseChannel, cause)
	}
	a.hold()
	c, err := g.set.openSettled(ctx, l.dest, l, func(err error) {
		var e *SSHError
		if oe, ok := errors.AsType[*ssh.OpenChannelError](err); ok {
			reason, fields := channelRejection(oe, l.dest)
			e = newSSHError(reason, SSHPhaseChannel, errors.New("ssh: channel open rejected"))
			e.Fields = fields
		} else if err != nil {
			e = newSSHError(ReasonChannelRefused, SSHPhaseChannel, err)
		}
		a.unhold(e)
	})
	if err == nil {
		c.att = a
		a.handoff()
		return c, false, nil
	}
	if oe, ok := errors.AsType[*ssh.OpenChannelError](err); ok {
		reason, fields := channelRejection(oe, l.dest)
		return nil, false, a.fail(reason, SSHPhaseChannel, errors.New("ssh: channel open rejected: "+fields[0].Value), fields...)
	}
	if se, ok := errors.AsType[*SSHError](err); ok {
		return nil, false, a.failAs(se)
	}
	if _, ok := errors.AsType[*TunnelRetiredError](err); ok {
		return nil, true, a.fail(ReasonChannelRefused, SSHPhaseChannel, err)
	}
	if ctx.Err() != nil {
		cause := context.Cause(ctx)
		return nil, false, a.fail(classifySSH(cause, SSHPhaseChannel), SSHPhaseChannel, cause)
	}
	return nil, false, a.fail(ReasonChannelRefused, SSHPhaseChannel, err)
}

// channelRejection is a channel open rejection's reason and fields: its
// typed code and the message's length, never its text.
func channelRejection(oe *ssh.OpenChannelError, dest string) (string, []SSHField) {
	reason, name := ReasonChannelRefused, "other"
	switch oe.Reason {
	case ssh.Prohibited:
		reason, name = ReasonForwardingRefused, "Prohibited"
	case ssh.ConnectionFailed:
		reason, name = ReasonTargetUnreachable, "ConnectionFailed"
	case ssh.UnknownChannelType:
		name = "UnknownChannelType"
	case ssh.ResourceShortage:
		name = "ResourceShortage"
	}
	return reason, []SSHField{{"reject", name}, {"reject_msg_len", strconv.Itoa(len(oe.Message))}, {"dest", dest}}
}

func opFrom(ctx context.Context) context.Context {
	c, _ := ctx.Value(opKey{}).(context.Context)
	return c
}

// refuseSSH is a connect refused before any dial, its error published;
// env is its start line's route fields.
func refuseSSH(env []SSHField, reason string, phase SSHPhase, cause error) error {
	return refuseSSHAs(env, newSSHError(reason, phase, cause))
}

// refusePin is a route pin's error, refused typed when it is a TLS
// conflict or a service stub failure, else as is.
func refusePin(env []SSHField, err error) error {
	switch {
	case errors.As(err, new(*config.SSHTLSConflictError)):
		return refuseSSH(env, ReasonTLSConflict, SSHPhaseStart, err)
	case errors.Is(err, config.ErrServiceStub):
		return refuseSSH(env, ReasonServiceStub, SSHPhaseStart, err)
	}
	return err
}

// refuseSSHAs is refuseSSH of se, a typed refusal, its store and hint kept.
func refuseSSHAs(env []SSHField, se *SSHError) error {
	r := newAttemptRecorder("connect", sshTraceSink, env...)
	return r.commit(r.op.failAs(se), time.Time{})
}

// sshConnector is the production session connect: a fresh trust
// evaluation, the handshake verified against it, the session published
// to the trust store, which retires it when a later decision refuses it.
func sshConnector(s config.SSHSettings, creds *sshCredentials) func(context.Context, *AttemptRecorder, time.Time) (*sshGen, error) {
	return func(ctx context.Context, r *AttemptRecorder, deadline time.Time) (*sshGen, error) {
		a := r.start(sessionKind(ctx), nil)
		// The trust read precedes any TCP: a deadline in it is the
		// store's (D151).
		a.enter(SSHPhaseHostKey)
		ts, err := newTrustStore()
		if err != nil {
			return nil, a.fail(ReasonTrustStore, SSHPhaseHostKey, err)
		}
		snap, err := ts.evaluate(ctx)
		if err != nil {
			se, _ := errors.AsType[*SSHError](err)
			return nil, a.failAs(se)
		}
		a.enter(SSHPhaseTCP)
		addr := endpointDial(s.Host, s.Port)
		var hostKey ssh.PublicKey
		check := ts.tracedHostKeyCallback(ctx, s.Host, s.Port, creds.committed, a)
		cb := func(h string, ra net.Addr, key ssh.PublicKey) error {
			hostKey = key
			return check(h, ra, key)
		}
		c, chans, reqs, err := sshHandshake(ctx, a, addr, s.User, creds, cb, pinnedHostKeyAlgorithms(snap.stores, addr), deadline)
		if err != nil {
			return nil, err
		}
		client := ssh.NewClient(c, chans, reqs)
		g := newSSHGen(client)
		g.attempt = a
		// The trust store may retire g as soon as it is published: its
		// close is set first.
		var mu sync.Mutex
		var sess *trustSession
		g.check = func() error {
			mu.Lock()
			defer mu.Unlock()
			return ts.checkOpen(sess)
		}
		g.close = func() {
			client.Close()
			mu.Lock()
			defer mu.Unlock()
			if sess != nil {
				ts.endSession(sess)
			}
		}
		ps, err := ts.publishSession(s.Host, s.Port, hostKey, func() {
			if !g.retire() {
				return
			}
			gen := SSHField{"gen", strconv.FormatUint(g.id, 10)}
			a.event(SSHField{"event", "trust-change"}, gen)
			a.event(SSHField{"event", "retire"}, SSHField{"cause", "trust-change"}, gen)
		})
		if err != nil {
			client.Close()
			se, _ := errors.AsType[*SSHError](err)
			return nil, a.failAs(se)
		}
		mu.Lock()
		sess = ps
		mu.Unlock()
		a.done()
		go g.keepAlive(client)
		go func() {
			client.Wait()
			g.set.retireFor("transport")
		}()
		return g, nil
	}
}

// connectOverTunnel is pgmo.Connect of co through l. The operation's
// trace is committed here; a pool pgmo discards is closed in the
// background, and l is released only once it has, within
// sshCleanupDeadline.
func connectOverTunnel(ctx context.Context, co pgmo.ConnectionOptions, l *sshLease) (*pgmo.Server, error) {
	r := newAttemptRecorder("connect", sshTraceSink, sshStartFields(l.snap)...)
	var mu sync.Mutex
	var cleanups []<-chan struct{}
	dctx := context.WithValue(withRecorder(ctx, r), opKey{}, ctx)
	srv, err := pgmo.Connect(dctx, co, pgmo.WithTransport(l.dial, sshLookup), pgmo.WithErrorMapper(MapDriverError), pgmo.WithCleanupNotify(func(done <-chan struct{}) {
		mu.Lock()
		cleanups = append(cleanups, done)
		mu.Unlock()
		l.addCleanup(done)
	}))
	deadline, _ := ctx.Deadline()
	if err != nil {
		se := r.commit(err, deadline)
		mu.Lock()
		pending := cleanups
		mu.Unlock()
		end := trackCleanup()
		go awaitCleanups(pending, func() {
			l.release()
			end()
		})
		if se != nil {
			return nil, se
		}
		return nil, err
	}
	r.commit(nil, deadline)
	return srv, nil
}

// sshCleanups are the lease releases still waiting on pool cleanups, for
// AwaitSSHCleanups.
var sshCleanups struct {
	sync.Mutex
	open map[chan struct{}]bool
}

// trackCleanup registers a pending release; end, called once, ends it.
func trackCleanup() (end func()) {
	c := make(chan struct{})
	sshCleanups.Lock()
	if sshCleanups.open == nil {
		sshCleanups.open = map[chan struct{}]bool{}
	}
	sshCleanups.open[c] = true
	sshCleanups.Unlock()
	return func() {
		sshCleanups.Lock()
		delete(sshCleanups.open, c)
		sshCleanups.Unlock()
		close(c)
	}
}

// AwaitSSHCleanups is the shutdown fence (FR-056): it waits, up to
// sshCleanupDeadline, for the pending lease releases, closed connections'
// and discarded pools' alike, and reports whether none is left.
func AwaitSSHCleanups() bool {
	sshCleanups.Lock()
	pending := make([]chan struct{}, 0, len(sshCleanups.open))
	for c := range sshCleanups.open {
		pending = append(pending, c)
	}
	sshCleanups.Unlock()
	t := time.NewTimer(sshCleanupDeadline)
	defer t.Stop()
	for _, c := range pending {
		select {
		case <-c:
		case <-t.C:
			return false
		}
	}
	return true
}

// awaitCleanups runs then once every pending cleanup is done, or at
// sshCleanupDeadline.
func awaitCleanups(pending []<-chan struct{}, then func()) {
	t := time.NewTimer(sshCleanupDeadline)
	defer t.Stop()
wait:
	for _, done := range pending {
		select {
		case <-done:
		case <-t.C:
			break wait
		}
	}
	then()
}
