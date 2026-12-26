package db

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db/sshtest"
	"golang.org/x/crypto/ssh"
)

// pipeChannel is an ssh.Channel over one end of a net.Pipe; its peer
// answers CLOSE at once.
type pipeChannel struct {
	net.Conn
	reqs chan *ssh.Request
	once sync.Once
}

func (c *pipeChannel) Close() error {
	c.once.Do(func() { close(c.reqs) })
	return c.Conn.Close()
}
func (c *pipeChannel) CloseWrite() error                              { return nil }
func (c *pipeChannel) SendRequest(string, bool, []byte) (bool, error) { return false, nil }
func (c *pipeChannel) Stderr() io.ReadWriter                          { return nil }

// stubChannel is a channel to a session of stub.
func stubChannel(stub *sshtest.PGStub) (ssh.Channel, <-chan *ssh.Request, error) {
	a, b := net.Pipe()
	go stub.Serve(b)
	c := &pipeChannel{Conn: a, reqs: make(chan *ssh.Request)}
	return c, c.reqs, nil
}

// scriptOpener answers the nth OpenChannel with open(n).
type scriptOpener struct {
	mu   sync.Mutex
	n    int
	open func(n int) (ssh.Channel, <-chan *ssh.Request, error)
}

func (o *scriptOpener) OpenChannel(_ string, _ []byte) (ssh.Channel, <-chan *ssh.Request, error) {
	o.mu.Lock()
	n := o.n
	o.n++
	o.mu.Unlock()
	return o.open(n)
}

// fakeLease is a lease on a session whose generations open channels on o,
// routed to dbAddr.
func fakeLease(t *testing.T, o channelOpener, dbAddr string) (*sshLease, *sshGen) {
	t.Helper()
	h, p, err := net.SplitHostPort(dbAddr)
	if err != nil {
		t.Fatal(err)
	}
	g := newSSHGen(o)
	s := &sshSession{connect: func(context.Context, *AttemptRecorder, time.Time) (*sshGen, error) { return g, nil }}
	l := s.lease(config.RouteSnapshot{Route: config.Route{DBHost: h, DBPort: p}}, time.Minute)
	t.Cleanup(l.release)
	return l, g
}

// fixtureLease is a lease on f's bastion.
func fixtureLease(t *testing.T, f *tunnelFixture) *sshLease {
	t.Helper()
	creds, err := resolveSSHCredentials(f.conn.SSH, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	l := tunnels.acquire(config.SnapshotOf(&f.conn), f.conn.SSH, creds, connectTimeout)
	t.Cleanup(l.release)
	return l
}

func (f *tunnelFixture) dbAddr() string {
	return net.JoinHostPort(f.conn.Host, strconv.Itoa(f.conn.Port))
}

type traceLog struct {
	mu    sync.Mutex
	lines []string
}

// captureTrace sends the SSH trace of t's connects to the returned log.
func captureTrace(t *testing.T) *traceLog {
	l := &traceLog{}
	old := sshTraceSink
	sshTraceSink = func(s string) { l.mu.Lock(); l.lines = append(l.lines, s); l.mu.Unlock() }
	t.Cleanup(func() { sshTraceSink = old })
	return l
}

func (l *traceLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

// fails is the trace's fail lines.
func (l *traceLog) fails() []string {
	var out []string
	for _, s := range l.all() {
		if strings.Contains(s, " result=fail") {
			out = append(out, s)
		}
	}
	return out
}

func asSSH(t *testing.T, err error) *SSHError {
	t.Helper()
	se, ok := errors.AsType[*SSHError](err)
	if !ok {
		t.Fatalf("not an SSHError: %v", err)
	}
	return se
}

func wantReason(t *testing.T, err error, reason string, phase SSHPhase) *SSHError {
	t.Helper()
	se := asSSH(t, err)
	if se.Reason != reason || phase != "" && se.Phase != phase {
		t.Fatalf("got %s phase=%s, want %s phase=%s (%v)", se.Reason, se.Phase, reason, phase, err)
	}
	return se
}

func slots(cs *channelSet) int {
	a, p, c := cs.counts()
	return a + p + c
}

func TestTunnelNeverDialsDirect(t *testing.T) {
	f := newTunnelFixture(t)
	sc, err := Connect(t.Context(), f.conn, RoleQuery)
	if err != nil {
		t.Fatal(err)
	}
	var v int
	if err := sc.Server.Pool().QueryRow(t.Context(), "SELECT 1").Scan(&v, new(string)); err != nil {
		t.Fatal(err)
	}
	sc.Close()
	if n := f.direct.Accepts(); n != 0 {
		t.Errorf("%d direct dials", n)
	}
	reqs := f.srv.Requests()
	if len(reqs) == 0 {
		t.Fatal("no request through the bastion")
	}
	for _, r := range reqs {
		if r.Kind == "channel" && (r.Type != "direct-tcpip" || r.Dest != f.dbAddr()) {
			t.Errorf("request %+v", r)
		}
	}
	if fb := f.srv.Forbidden(); len(fb) > 0 {
		t.Errorf("forbidden: %+v", fb)
	}
}

func TestSSHSessionSharingKey(t *testing.T) {
	f := newTunnelFixture(t)
	a, err := Connect(t.Context(), f.conn, RoleQuery)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := Connect(t.Context(), f.conn, RoleExplorer)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if n := f.srv.Counts().Verified; n != 1 {
		t.Errorf("one record, two owners: %d SSH logins, want 1", n)
	}
	other := f.conn
	other.RecordID = "another-record"
	c, err := Connect(t.Context(), other, RoleQuery)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if n := f.srv.Counts().Verified; n != 2 {
		t.Errorf("another record: %d SSH logins, want 2", n)
	}

	base := config.RouteSnapshot{ID: "rec", Route: config.Route{SSHToken: "bastion", SSHUser: "u", SSHAuth: string(config.SSHAuthKey), KeyFile: "k"}}
	with := func(edit func(*config.RouteSnapshot)) config.RouteSnapshot { s := base; edit(&s); return s }
	agent := with(func(s *config.RouteSnapshot) { s.Route.SSHAuth, s.Route.KeyFile = string(config.SSHAuthAgent), "" })
	for _, tc := range []struct {
		name  string
		a, b  config.RouteSnapshot
		share bool
	}{
		{"same record", base, base, true},
		{"ssh user", base, with(func(s *config.RouteSnapshot) { s.Route.SSHUser = "v" }), false},
		{"auth method", base, with(func(s *config.RouteSnapshot) { s.Route.SSHAuth = string(config.SSHAuthPassword) }), false},
		{"key file", base, with(func(s *config.RouteSnapshot) { s.Route.KeyFile = "k2" }), false},
		{"agent same record", agent, agent, true},
		{"agent other record", agent, with(func(s *config.RouteSnapshot) { *s = agent; s.ID = "rec2" }), false},
	} {
		if got := sessionKeyOf(tc.a) == sessionKeyOf(tc.b); got != tc.share {
			t.Errorf("%s: shared=%v, want %v", tc.name, got, tc.share)
		}
	}

	// A password other than the live session's is not answered by it: the
	// typed one must log in itself (a changed or mistyped password).
	pw := func(s string) *sshCredentials {
		return &sshCredentials{method: config.SSHAuthPassword, password: func() []byte { return []byte(s) }}
	}
	snap := with(func(s *config.RouteSnapshot) {
		s.ID, s.Route.SSHAuth, s.Route.KeyFile = "pw-rec", string(config.SSHAuthPassword), ""
	})
	set := &config.SSHSettings{Host: "bastion", Port: 22, User: "u", Auth: config.SSHAuthPassword}
	old := tunnels.acquire(snap, set, pw("old"), connectTimeout)
	defer old.release()
	same := tunnels.acquire(snap, set, pw("old"), connectTimeout)
	defer same.release()
	typed := tunnels.acquire(snap, set, pw("new"), connectTimeout)
	defer typed.release()
	if same.s != old.s {
		t.Error("the same password: a second SSH session")
	}
	if typed.s == old.s {
		t.Error("another password reused the live SSH session")
	}
}

// TestSSHRouteFailsClosed: only a valid record is dialled; any other state,
// or a password route with no password, is refused before the bastion.
func TestSSHRouteFailsClosed(t *testing.T) {
	f := newTunnelFixture(t)
	// A TLS resolution would fail on the absent service, a key read on the
	// absent key file: neither may run for a refused record.
	t.Setenv("PGSERVICEFILE", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("PGSERVICE", "absent")
	f.conn.SSH.KeyFile = filepath.Join(t.TempDir(), "absent")
	tunnels.mu.Lock()
	sessions := len(tunnels.sessions)
	tunnels.mu.Unlock()
	for _, tc := range []struct {
		state  config.SSHState
		auth   config.SSHAuth
		reason string
	}{
		{config.SSHStateNotAuthorized, config.SSHAuthKey, ReasonRouteNotAuthorized},
		{"", config.SSHAuthKey, ReasonRouteNotAuthorized},
		{config.SSHStateInvalid, config.SSHAuthKey, ReasonUnsupported},
		{config.SSHStateNoSecretSaved, config.SSHAuthKey, ReasonSecretMissing},
		{config.SSHStateValid, config.SSHAuthPassword, ReasonSecretMissing},
	} {
		conn := f.conn
		s := *conn.SSH
		conn.SSH, conn.SSHState, s.Auth = &s, tc.state, tc.auth
		if tc.auth == config.SSHAuthPassword {
			// A valid record: pinned, then refused for its missing secret.
			s.KeyFile = ""
			t.Setenv("PGSERVICE", "")
		}
		_, err := Connect(t.Context(), conn, RoleQuery)
		if se := asSSH(t, err); se.Reason != tc.reason || !se.Final() || strings.Contains(err.Error(), "Key file") {
			t.Errorf("%s/%s: err = %v", tc.state, tc.auth, err)
		}
	}
	tunnels.mu.Lock()
	defer tunnels.mu.Unlock()
	if n := len(tunnels.sessions); n != sessions {
		t.Errorf("a refused record leased a session: %d sessions, want %d", n, sessions)
	}
	if c := f.srv.Counts(); c.Verified != 0 || c.Opens != 0 || f.direct.Accepts() != 0 {
		t.Errorf("refused record reached a server: %+v", c)
	}
}

func TestTransportDestinationMustMatchRoute(t *testing.T) {
	f := newTunnelFixture(t)
	l := fixtureLease(t, f)
	for _, addr := range []string{"127.0.0.1:1", "10.0.0.1:" + strconv.Itoa(f.conn.Port)} {
		_, err := l.dial(t.Context(), "tcp", addr)
		wantReason(t, err, ReasonRouteNotAuthorized, SSHPhaseChannel)
	}
	_, err := l.dial(t.Context(), "unix", "/tmp/.s.PGSQL.5432")
	wantReason(t, err, ReasonRouteNotAuthorized, SSHPhaseChannel)
	if c := f.srv.Counts(); c.Opens != 0 || c.Verified != 0 {
		t.Errorf("refused destination reached the bastion: %+v", c)
	}
}

func TestTunnelConnDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &sshtest.FakeOpener{}
		cs := newSSHGen(o).set
		c, err := cs.open(t.Context(), "db:5432", nil)
		if err != nil {
			t.Fatal(err)
		}
		c.SetReadDeadline(time.Now().Add(time.Second))
		if _, err := c.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("read past deadline: %v", err)
		}
		c.SetWriteDeadline(time.Now().Add(-time.Second))
		if _, err := c.Write([]byte("x")); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("write past deadline: %v", err)
		}
		ch := o.Opened()[0]
		if ch.Closed() {
			t.Fatal("a deadline closed the channel")
		}
		c.SetDeadline(time.Time{})
		ch.Feed([]byte("ok"))
		b := make([]byte, 2)
		if _, err := io.ReadFull(c, b); err != nil || string(b) != "ok" {
			t.Fatalf("read after the deadline cleared: %q %v", b, err)
		}
		c.Close()
		ch.ReplyClose()
	})
}

func TestTunnelConnGracefulClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &sshtest.FakeOpener{}
		cs := newSSHGen(o).set
		c, _ := cs.open(t.Context(), "db:5432", nil)
		c.Write([]byte("terminate"))
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		ch := o.Opened()[0]
		if string(ch.Written()) != "terminate" || !ch.Closed() {
			t.Fatalf("written %q, closed %v", ch.Written(), ch.Closed())
		}
		if _, _, closing := cs.counts(); closing != 1 {
			t.Fatalf("closing = %d before the peer's CLOSE", closing)
		}
		// A closing slot never goes back.
		cs.mark(c.s, slotActive)
		if _, _, closing := cs.counts(); closing != 1 {
			t.Fatal("a closing slot was marked active")
		}
		ch.ReplyClose()
		synctest.Wait()
		if n := slots(cs); n != 0 {
			t.Fatalf("%d slots after CLOSE", n)
		}
		if err := c.Close(); err != nil {
			t.Fatalf("second Close: %v", err)
		}
	})
}

func TestTunnelEOFWithoutClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &sshtest.FakeOpener{}
		cs := newSSHGen(o).set
		c, _ := cs.open(t.Context(), "db:5432", nil)
		ch := o.Opened()[0]
		ch.Feed([]byte("bye"))
		ch.SendEOF()
		b, err := io.ReadAll(c)
		if string(b) != "bye" || err != nil {
			t.Fatalf("read %q %v", b, err)
		}
		synctest.Wait()
		if n := slots(cs); n != 1 {
			t.Fatalf("EOF alone released the slot: %d", n)
		}
		c.Close()
		synctest.Wait()
		ch.ReplyClose()
		synctest.Wait()
		if n := slots(cs); n != 0 {
			t.Fatalf("%d slots after CLOSE", n)
		}
	})
}

func TestTunnelHealthySaturationRefusesNoRetire(t *testing.T) {
	// The spec's limits (data-model §5, §13).
	if sshChannelCap != 64 || sshUnsettledMax != 8 || sshRetainedMax != 32 {
		t.Fatalf("limits %d/%d/%d, want 64/8/32", sshChannelCap, sshUnsettledMax, sshRetainedMax)
	}
	synctest.Test(t, func(t *testing.T) {
		o := &sshtest.FakeOpener{}
		g := newSSHGen(o)
		var conns []*tunnelConn
		for range sshChannelCap {
			c, err := g.set.open(t.Context(), "db:5432", nil)
			if err != nil {
				t.Fatal(err)
			}
			conns = append(conns, c)
		}
		_, err := g.set.open(t.Context(), "db:5432", nil)
		wantReason(t, err, ReasonChannelLimit, SSHPhaseChannel)
		time.Sleep(2 * sshCleanupDeadline)
		synctest.Wait()
		if len(o.Opened()) != sshChannelCap || g.set.isRetired() || conns[0].Retired() {
			t.Fatalf("opened %d, retired %v", len(o.Opened()), g.set.isRetired())
		}
		conns[0].Close()
		o.Opened()[0].ReplyClose()
		synctest.Wait()
		c, err := g.set.open(t.Context(), "db:5432", nil)
		if err != nil {
			t.Fatalf("open after a slot freed: %v", err)
		}
		for i, c := range append(conns[1:], c) {
			c.Close()
			o.Opened()[i+1].ReplyClose()
		}
	})
}

// open is openSettled without a settle callback.
func (cs *channelSet) open(ctx context.Context, dest string, owner any) (*tunnelConn, error) {
	return cs.openSettled(ctx, dest, owner, func(error) {})
}

// gatedOpener holds every open until release closes, then opens on o.
type gatedOpener struct {
	o       *sshtest.FakeOpener
	release chan struct{}
}

func (g *gatedOpener) OpenChannel(name string, data []byte) (ssh.Channel, <-chan *ssh.Request, error) {
	<-g.release
	return g.o.OpenChannel(name, data)
}

func TestTunnelLateOpenCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := &gatedOpener{o: &sshtest.FakeOpener{}, release: make(chan struct{})}
		cs := newSSHGen(g).set
		ctx, cancel := context.WithCancel(t.Context())
		go func() { time.Sleep(time.Second); cancel() }()
		if _, err := cs.open(ctx, "db:5432", nil); !errors.Is(err, context.Canceled) {
			t.Fatalf("open: %v", err)
		}
		if _, p, _ := cs.counts(); p != 1 {
			t.Fatalf("abandoned open not pending: %d", p)
		}
		close(g.release)
		synctest.Wait()
		ch := g.o.Opened()[0]
		if !ch.Closed() {
			t.Fatal("the late channel was not closed")
		}
		if _, _, c := cs.counts(); c != 1 {
			t.Fatalf("late channel not closing: %d", c)
		}
		ch.ReplyClose()
		synctest.Wait()
		if n := slots(cs); n != 0 {
			t.Fatalf("%d slots", n)
		}
	})
}

func TestTunnelStalledCleanupRetires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &sshtest.FakeOpener{}
		g := newSSHGen(o)
		var conns []*tunnelConn
		for range sshUnsettledMax + 1 {
			c, _ := g.set.open(t.Context(), "db:5432", nil)
			conns = append(conns, c)
		}
		for _, c := range conns[:sshUnsettledMax] {
			c.Close()
		}
		time.Sleep(sshCleanupDeadline + time.Second)
		synctest.Wait()
		if g.set.isRetired() {
			t.Fatal("retired with only 8 stuck closes")
		}
		conns[sshUnsettledMax].Close()
		time.Sleep(sshCleanupDeadline + time.Second)
		synctest.Wait()
		if !g.set.isRetired() || !conns[0].Retired() {
			t.Fatal("9 closes stuck past the deadline did not retire the session")
		}
		if _, err := g.set.open(t.Context(), "db:5432", nil); !errors.As(err, new(*TunnelRetiredError)) {
			t.Fatalf("open on a retired generation: %v", err)
		}
		for _, ch := range o.Opened() {
			ch.ReplyClose()
		}
	})
}

func TestTunnelStalledStartup(t *testing.T) {
	stub := &sshtest.PGStub{Script: sshtest.PGNeverAnswer}
	t.Cleanup(stub.Close)
	o := &scriptOpener{open: func(int) (ssh.Channel, <-chan *ssh.Request, error) { return stubChannel(stub) }}
	l, g := fakeLease(t, o, "127.0.0.1:5432")
	tr := captureTrace(t)
	ctx := armWhen(t.Context(), func() bool { return len(stub.Startups()) == 1 })
	start := time.Now()
	_, err := connectOverTunnel(ctx, fakeOptions(pgmo.SSLModeDisable), l)
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("stalled startup took %v", d)
	}
	wantReason(t, err, ReasonPGOther, SSHPhasePG)
	if len(tr.fails()) == 0 {
		t.Error("no fail line")
	}
	deadline := time.Now().Add(3 * time.Second)
	for slots(g.set) != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := slots(g.set); n != 0 {
		t.Errorf("%d channels left after the stalled startup", n)
	}
}

// fakeOptions are the options of a fake lease's database at sslmode.
func fakeOptions(sslmode pgmo.SSLMode) pgmo.ConnectionOptions {
	return pgmo.ConnectionOptions{Host: "127.0.0.1", Port: 5432, Database: "postgres", User: "pg", Password: "pw",
		SSLMode: sslmode, ConnectTimeout: 2 * time.Second}
}

func TestTunnelWithheldChannelReplies(t *testing.T) {
	f := newTunnelFixture(t)
	f.srv.Faults.WithholdOpen = true
	l := fixtureLease(t, f)
	ctx := armWhen(t.Context(), func() bool { return f.srv.Counts().Opens == 1 })
	_, err := l.dial(ctx, "tcp", f.dbAddr())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("withheld open: %v", err)
	}
	wantReason(t, err, ReasonTimeout, SSHPhaseChannel)
	l.s.mu.Lock()
	g := l.s.cur
	l.s.mu.Unlock()
	if _, p, _ := g.set.counts(); p != 1 {
		t.Fatalf("the withheld open is not pending: %d", p)
	}
	sshtest.NoLeaks(t, f.srv)
	l.release()
}

// TestTunnelDroppedConnectionRedials: a bastion connection lost under a
// pending open retires its generation, and the dial logs in again.
func TestTunnelDroppedConnectionRedials(t *testing.T) {
	f := newTunnelFixture(t)
	f.srv.Faults.DropFirstOpen = true
	l := fixtureLease(t, f)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	c, err := l.dial(ctx, "tcp", f.dbAddr())
	if err != nil {
		t.Fatalf("dial over a dropped connection: %v", err)
	}
	c.Close()
	if n := f.srv.Counts().Opens; n != 2 {
		t.Errorf("%d opens, want the dropped one and one after the redial", n)
	}
}

// TestTransportLossRetireTraced: a bastion connection lost under a live
// session retires its generation with a transport retire event.
func TestTransportLossRetireTraced(t *testing.T) {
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
	f.srv.Close()
	want := "attempt=" + g.attempt.id + " phase=session result=ok"
	ev := "event=retire cause=transport gen=" + strconv.FormatUint(g.id, 10)
	waitFor(t, func() bool {
		return slices.ContainsFunc(tr.all(), func(s string) bool { return strings.Contains(s, want) && strings.Contains(s, ev) })
	})
}

func TestTunnelWithheldReplyRetires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := &gatedOpener{o: &sshtest.FakeOpener{}, release: make(chan struct{})}
		gen := newSSHGen(g)
		for range sshUnsettledMax + 1 {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			if _, err := gen.set.open(ctx, "db:5432", nil); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("withheld open: %v", err)
			}
			cancel()
		}
		time.Sleep(sshCleanupDeadline)
		synctest.Wait()
		if !gen.set.isRetired() {
			t.Fatal("9 withheld opens past the deadline did not retire the session")
		}
		close(g.release)
		synctest.Wait()
		for _, ch := range g.o.Opened() {
			ch.ReplyClose()
		}
	})
}

// spyOpener records the slots reserved when each OpenChannel starts.
type spyOpener struct {
	sshtest.FakeOpener
	set  *channelSet
	seen []int
}

func (o *spyOpener) OpenChannel(name string, data []byte) (ssh.Channel, <-chan *ssh.Request, error) {
	o.seen = append(o.seen, slots(o.set))
	return o.FakeOpener.OpenChannel(name, data)
}

func TestTunnelOpenReservesBeforeLaunch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &spyOpener{}
		g := newSSHGen(o)
		o.set = g.set
		for range sshChannelCap + 1 {
			g.set.open(t.Context(), "db:5432", nil)
		}
		if len(o.seen) != sshChannelCap {
			t.Fatalf("%d opens launched, want %d", len(o.seen), sshChannelCap)
		}
		for i, n := range o.seen {
			if n != i+1 {
				t.Fatalf("open %d launched with %d slots reserved, want %d", i, n, i+1)
			}
		}
		g.retire()
		for _, ch := range o.Opened() {
			ch.ReplyClose()
		}
	})
}

func TestTunnelCleanupAccountedBeforeWrites(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &sshtest.FakeOpener{}
		cs := newSSHGen(o).set
		c, _ := cs.open(t.Context(), "db:5432", nil)
		ch := o.Opened()[0]
		ch.BlockWrites()
		c.Write([]byte("terminate"))
		c.Close()
		synctest.Wait()
		if _, _, closing := cs.counts(); closing != 1 || ch.Closed() {
			t.Fatalf("closing = %d, channel closed %v while the drain is held", closing, ch.Closed())
		}
		ch.ReleaseWrites()
		synctest.Wait()
		if string(ch.Written()) != "terminate" || !ch.Closed() {
			t.Fatalf("written %q, closed %v", ch.Written(), ch.Closed())
		}
		ch.ReplyClose()
		synctest.Wait()
		if n := slots(cs); n != 0 {
			t.Fatalf("%d slots", n)
		}
	})
}

func TestTunnelRequestsDuringCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &sshtest.FakeOpener{}
		cs := newSSHGen(o).set
		c, _ := cs.open(t.Context(), "db:5432", nil)
		ch := o.Opened()[0]
		ch.PeerRequest("keepalive@openssh.com")
		c.Close()
		synctest.Wait()
		ch.PeerRequest("keepalive@openssh.com")
		ch.PeerRequest("exit-status")
		ch.ReplyClose()
		synctest.Wait()
		if n := slots(cs); n != 0 {
			t.Fatalf("%d slots", n)
		}
	})
}

func TestChannelOpenRejectionReasons(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reject ssh.RejectionReason
		reason string
	}{
		{"Prohibited", ssh.Prohibited, ReasonForwardingRefused},
		{"ConnectionFailed", ssh.ConnectionFailed, ReasonTargetUnreachable},
		{"ResourceShortage", ssh.ResourceShortage, ReasonChannelRefused},
		{"UnknownChannelType", ssh.UnknownChannelType, ReasonChannelRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTunnelFixture(t)
			f.srv.Faults.Reject, f.srv.Faults.RejectMessage = tc.reject, "CANARY-reject-text"
			l := fixtureLease(t, f)
			_, err := l.dial(t.Context(), "tcp", f.dbAddr())
			se := wantReason(t, err, tc.reason, SSHPhaseChannel)
			if strings.Contains(err.Error(), "CANARY") || strings.Contains(fieldsText(se.Fields), "CANARY") {
				t.Errorf("peer text leaked: %v %v", err, se.Fields)
			}
			if !fieldIs(se.Fields, "reject", tc.name) || !fieldIs(se.Fields, "reject_msg_len", "18") {
				t.Errorf("fields %v", se.Fields)
			}
		})
	}
}

func fieldsText(fs []SSHField) string {
	var b strings.Builder
	for _, f := range fs {
		b.WriteString(f.Key + "=" + f.Value + " ")
	}
	return b.String()
}

func fieldIs(fs []SSHField, k, v string) bool {
	for _, f := range fs {
		if f.Key == k && f.Value == v {
			return true
		}
	}
	return false
}

func TestSSHChildSnapshotBeforeDirectFallback(t *testing.T) {
	f := newTunnelFixture(t)
	parent, err := Connect(t.Context(), f.conn, RoleExplorer)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	child := f.conn
	child.Database = "other"
	sc, err := ConnectChild(t.Context(), parent, child, RoleQuery)
	if err != nil {
		t.Fatalf("database-only child: %v", err)
	}
	sc.Close()
	st := f.stub.Startups()
	if last := st[len(st)-1]; last["database"] != "other" || last["application_name"] != RoleQuery.ApplicationName() {
		t.Errorf("child startup %v", last)
	}
	for name, mutate := range map[string]func(*config.Connection){
		"host":   func(c *config.Connection) { c.Host = "127.0.0.2" },
		"user":   func(c *config.Connection) { c.User = "other" },
		"no_ssh": func(c *config.Connection) { c.SSH = nil },
		"bastion": func(c *config.Connection) {
			s := *c.SSH
			s.User = "v"
			c.SSH = &s
		},
		"entra": func(c *config.Connection) { c.AuthMethod = config.AuthEntraMFA },
	} {
		c := f.conn
		mutate(&c)
		_, err := ConnectChild(t.Context(), parent, c, RoleQuery)
		if se, ok := errors.AsType[*SSHError](err); !ok || se.Reason != ReasonRouteNotAuthorized {
			t.Errorf("%s: %v, want %s", name, err, ReasonRouteNotAuthorized)
		}
	}
	if n := f.direct.Accepts(); n != 0 {
		t.Errorf("%d direct dials", n)
	}
	if _, err := ValidateEntra(EntraDraft{Connection: config.Connection{AuthMethod: config.AuthEntraMFA,
		Host: "h.example", SSH: f.conn.SSH}}); err == nil || !strings.Contains(err.Error(), "SSH") {
		t.Errorf("Entra on an SSH route: %v", err)
	}
}

// TestConnectTraceLines: a successful connect's trace carries the start
// environment, the host-key decision, and links each channel to its session.
func TestConnectTraceLines(t *testing.T) {
	f := newTunnelFixture(t)
	tr := captureTrace(t)
	sc, err := Connect(t.Context(), f.conn, RoleQuery)
	if err != nil {
		t.Fatal(err)
	}
	sc.Close()
	var start, hostkey, channel bool
	for _, s := range tr.all() {
		switch {
		case strings.Contains(s, "kind=connect") && !strings.Contains(s, " parent="):
			start = true
			for _, k := range []string{" pgms=", " os=", " xcrypto=", " route=", " ssh_user=u ", " auth=key ", " db=", " sslmode="} {
				if !strings.Contains(s, k) {
					t.Errorf("start line lacks %q: %s", k, s)
				}
			}
		case strings.Contains(s, "phase=hostkey result=ok"):
			hostkey = strings.Contains(s, " fp=SHA256:") && strings.Contains(s, ":match") && strings.Contains(s, " decision=accept")
		case strings.Contains(s, "kind=channel"):
			channel = true
			if !strings.Contains(s, " session=") {
				t.Errorf("channel without its session: %s", s)
			}
		}
	}
	if !start || !hostkey || !channel {
		t.Errorf("start=%v hostkey=%v channel=%v\n%s", start, hostkey, channel, strings.Join(tr.all(), "\n"))
	}
}

// heldClose is a channel whose Close waits for gate.
type heldClose struct {
	ssh.Channel
	gate chan struct{}
}

func (c heldClose) Close() error {
	<-c.gate
	return c.Channel.Close()
}

// TestReleaseCloseOutsideLock: an owner's release never waits for its
// channels' close, nor holds the session against another acquire.
func TestReleaseCloseOutsideLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		fo := &sshtest.FakeOpener{}
		o := &scriptOpener{open: func(int) (ssh.Channel, <-chan *ssh.Request, error) {
			ch, reqs, err := fo.OpenChannel("direct-tcpip", nil)
			return heldClose{ch, gate}, reqs, err
		}}
		s := newGenSession(o)
		l1, l2 := leaseOn(t, s.sshSession, "db", time.Minute), leaseOn(t, s.sshSession, "db", time.Minute)
		c, err := l1.dial(t.Context(), "tcp", "db:5432")
		if err != nil {
			t.Fatal(err)
		}
		released := make(chan struct{})
		go func() { l1.release(); close(released) }()
		synctest.Wait()
		select {
		case <-released:
		default:
			t.Error("the release waited for its channel's close")
		}
		l3 := s.lease(config.RouteSnapshot{Route: config.Route{DBHost: "db", DBPort: "5432"}}, time.Minute)
		c2, err := l2.dial(t.Context(), "tcp", "db:5432")
		if err != nil {
			t.Errorf("a dial while a close is held: %v", err)
		} else {
			c2.Close()
		}
		close(gate)
		c.Close()
		l3.release()
		synctest.Wait()
		for _, ch := range fo.Opened() {
			ch.ReplyClose()
		}
	})
}

// TestAwaitCleanupsEvery: the release waits for every pending cleanup,
// whichever ends last.
func TestAwaitCleanupsEvery(t *testing.T) {
	for _, held := range []int{0, 1} {
		synctest.Test(t, func(t *testing.T) {
			pending := []chan struct{}{make(chan struct{}), make(chan struct{})}
			close(pending[1-held])
			released := make(chan struct{})
			go awaitCleanups([]<-chan struct{}{pending[0], pending[1]}, func() { close(released) })
			time.Sleep(sshCleanupDeadline / 2)
			synctest.Wait()
			select {
			case <-released:
				t.Fatalf("released with cleanup %d still pending", held)
			default:
			}
			close(pending[held])
			synctest.Wait()
			select {
			case <-released:
			default:
				t.Fatal("not released once every cleanup ended")
			}
		})
	}
}

// TestAwaitCleanupsDeadline: past the deadline the wait ends, however
// many cleanups are still pending.
func TestAwaitCleanupsDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		released := make(chan struct{})
		go awaitCleanups([]<-chan struct{}{make(chan struct{}), make(chan struct{})}, func() { close(released) })
		time.Sleep(sshCleanupDeadline)
		synctest.Wait()
		select {
		case <-released:
		default:
			t.Fatal("not released at the deadline")
		}
	})
}
