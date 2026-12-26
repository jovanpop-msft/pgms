package sshtest

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/radix29/pgmo"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

func startServer(t *testing.T, s *Server) string {
	t.Helper()
	addr, err := s.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return addr
}

func clientConfig(auth ...ssh.AuthMethod) *ssh.ClientConfig {
	return &ssh.ClientConfig{User: "u", Auth: auth, HostKeyCallback: ssh.InsecureIgnoreHostKey()}
}

// handshake runs a client handshake over a loopback connection that
// fails after d.
func handshake(addr string, cfg *ssh.ClientConfig, d time.Duration) (*ssh.Client, error) {
	c, err := net.Dial("tcp", addr)
	if err != nil {
		return nil, err
	}
	c.SetDeadline(time.Now().Add(d))
	sc, chans, reqs, err := ssh.NewClientConn(c, addr, cfg)
	if err != nil {
		c.Close()
		return nil, err
	}
	c.SetDeadline(time.Time{})
	return ssh.NewClient(sc, chans, reqs), nil
}

func newKey(t *testing.T) ssh.Signer {
	t.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// blocked reports whether f is still running after d; it is left running.
func blocked(d time.Duration, f func()) bool {
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
		return false
	case <-time.After(d):
		return true
	}
}

func TestServerAuthCounters(t *testing.T) {
	key := newKey(t)
	srv := &Server{User: "u", Password: "pw", AuthorizedKeys: []ssh.PublicKey{key.PublicKey()},
		KeyboardInteractive: func(ask ssh.KeyboardInteractiveChallenge) error {
			ans, err := ask("", "", []string{"Password: "}, []bool{false})
			if err != nil || len(ans) != 1 || ans[0] != "pw" {
				return errors.New("refused")
			}
			return nil
		}}
	addr := startServer(t, srv)
	var sigs Signatures
	ki := ssh.KeyboardInteractive(func(_, _ string, q []string, _ []bool) ([]string, error) {
		return []string{"pw"}, nil
	})
	for _, auth := range []ssh.AuthMethod{ssh.Password("pw"), ssh.PublicKeys(sigs.Signer(key)), ki} {
		c, err := handshake(addr, clientConfig(auth), 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
	}
	got := srv.Counts()
	if !got.AuthRequested || got.Passwords != 1 || got.Verified != 1 || got.KIExchanges != 1 || got.KIResponses != 1 {
		t.Errorf("counts = %+v", got)
	}
	if sigs.Count() != 1 {
		t.Errorf("signatures = %d, want 1", sigs.Count())
	}
	if got.AuthLog["password"] != 1 || got.AuthLog["publickey"] != 1 || got.AuthLog["keyboard-interactive"] != 1 {
		t.Errorf("auth log = %v", got.AuthLog)
	}
	if _, ok := sigs.Signer(key).(ssh.AlgorithmSigner); !ok {
		t.Error("counting signer lost AlgorithmSigner")
	}
	if _, err := handshake(addr, clientConfig(ssh.Password("bad")), 5*time.Second); err == nil {
		t.Error("wrong password accepted")
	}
}

func TestServerDirectTCPIP(t *testing.T) {
	stub := &PGStub{}
	stubAddr, err := stub.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stub.Close)
	srv := &Server{NoClientAuth: true, Targets: map[string]string{"db.internal:5432": stubAddr}}
	c, err := handshake(startServer(t, srv), clientConfig(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	conn, err := c.Dial("tcp", "db.internal:5432")
	if err != nil {
		t.Fatal(err)
	}
	fe := pgproto3.NewFrontend(conn, conn)
	fe.Send(&pgproto3.StartupMessage{ProtocolVersion: pgproto3.ProtocolVersionNumber,
		Parameters: map[string]string{"user": "u", "database": "d"}})
	if err := fe.Flush(); err != nil {
		t.Fatal(err)
	}
	if m, err := fe.Receive(); err != nil {
		t.Fatal(err)
	} else if _, ok := m.(*pgproto3.AuthenticationOk); !ok {
		t.Fatalf("got %T", m)
	}
	conn.Close()

	cc, err := c.Dial("tcp", "db.internal:5432")
	if err != nil {
		t.Fatal(err)
	}
	fe = pgproto3.NewFrontend(cc, cc)
	fe.Send(&pgproto3.CancelRequest{ProcessID: 1, SecretKey: []byte{1, 2, 3, 4}})
	if err := fe.Flush(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(cc); err != nil {
		t.Fatal(err)
	}
	cc.Close()

	var oe *ssh.OpenChannelError
	if _, err := c.Dial("tcp", "other:5432"); !errors.As(err, &oe) || oe.Reason != ssh.ConnectionFailed {
		t.Errorf("unmapped destination: %v", err)
	}
	if _, err := c.NewSession(); err == nil {
		t.Error("session channel accepted")
	}
	if _, err := c.Listen("tcp", "127.0.0.1:0"); err == nil {
		t.Error("tcpip-forward accepted")
	}
	if ok, _, err := c.SendRequest("keepalive@openssh.com", true, nil); ok || err != nil {
		t.Errorf("keep-alive = %v, %v", ok, err)
	}

	got := srv.Counts()
	if got.Opens != 3 || got.PGDials != 2 || got.Cancels != 1 || len(stub.Startups()) != 1 {
		t.Errorf("counts = %+v, startups %d", got, len(stub.Startups()))
	}
	var dests, forbidden []string
	for _, r := range srv.Requests() {
		if r.Type == "direct-tcpip" {
			dests = append(dests, r.Dest)
		}
	}
	for _, r := range srv.Forbidden() {
		forbidden = append(forbidden, r.Type)
	}
	if fmt.Sprint(dests) != "[db.internal:5432 db.internal:5432 other:5432]" {
		t.Errorf("destinations = %v", dests)
	}
	if fmt.Sprint(forbidden) != "[session tcpip-forward]" {
		t.Errorf("forbidden = %v", forbidden)
	}
}

func TestFakeChannel(t *testing.T) {
	o := &FakeOpener{}
	ch, reqs, err := o.OpenChannel("direct-tcpip", []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	fc := o.Opened()[0]
	fc.Feed([]byte("hi"))
	fc.SendEOF()
	if b, err := io.ReadAll(ch); string(b) != "hi" || err != nil {
		t.Errorf("read %q, %v", b, err)
	}
	fc.BlockWrites()
	wrote := make(chan struct{})
	go func() { ch.Write([]byte("w")); close(wrote) }()
	select {
	case <-wrote:
		t.Error("write not blocked")
	case <-time.After(100 * time.Millisecond):
	}
	fc.ReleaseWrites()
	<-wrote
	if _, err := ch.Write([]byte("v")); err != nil {
		t.Fatal(err)
	}
	if ok, err := ch.SendRequest("ping", true, nil); ok || err != nil {
		t.Errorf("request = %v, %v", ok, err)
	}
	go fc.PeerRequest("exit-status")
	if r := <-reqs; r.Type != "exit-status" {
		t.Errorf("peer request %q", r.Type)
	}
	if err := ch.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-reqs:
		t.Fatal("requests closed before the CLOSE reply")
	case <-time.After(50 * time.Millisecond):
	}
	fc.ReplyClose()
	if _, ok := <-reqs; ok {
		t.Error("requests open after the CLOSE reply")
	}
	if string(fc.Written()) != "wv" || fmt.Sprint(fc.Sent()) != "[ping]" || !fc.Closed() {
		t.Errorf("written %q, sent %v, closed %v", fc.Written(), fc.Sent(), fc.Closed())
	}
	o.Err = &ssh.OpenChannelError{Reason: ssh.Prohibited}
	if _, _, err := o.OpenChannel("direct-tcpip", nil); err != o.Err {
		t.Errorf("open error %v", err)
	}
}

func TestFaults(t *testing.T) {
	const canary = "CANARY-7f3a"
	open := func(t *testing.T, f Faults) (*Server, *ssh.Client) {
		srv := &Server{NoClientAuth: true, Faults: f, Targets: map[string]string{"db:5432": "127.0.0.1:1"}}
		c, err := handshake(startServer(t, srv), clientConfig(), 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return srv, c
	}
	t.Run("withhold_open", func(t *testing.T) {
		srv, c := open(t, Faults{WithholdOpen: true})
		if !blocked(200*time.Millisecond, func() { c.Dial("tcp", "db:5432") }) {
			t.Fatal("open answered")
		}
		if ok, _, err := c.SendRequest("keepalive@openssh.com", true, nil); ok || err != nil {
			t.Errorf("keep-alive = %v, %v", ok, err)
		}
		if srv.Counts().Opens != 1 {
			t.Errorf("opens = %d", srv.Counts().Opens)
		}
	})
	t.Run("withhold_keepalive", func(t *testing.T) {
		srv, c := open(t, Faults{WithholdKeepAlive: true})
		if !blocked(200*time.Millisecond, func() { c.SendRequest("keepalive@openssh.com", true, nil) }) {
			t.Fatal("keep-alive answered")
		}
		if r := srv.Requests(); len(r) != 1 || r[0].Kind != "global" {
			t.Errorf("requests = %v", r)
		}
	})
	t.Run("reject_canary", func(t *testing.T) {
		_, c := open(t, Faults{Reject: ssh.Prohibited, RejectMessage: canary})
		var oe *ssh.OpenChannelError
		if _, err := c.Dial("tcp", "db:5432"); !errors.As(err, &oe) || oe.Reason != ssh.Prohibited || oe.Message != canary {
			t.Errorf("open = %v", err)
		}
	})
	t.Run("never_read", func(t *testing.T) {
		_, c := open(t, Faults{NeverRead: true})
		ch, err := c.Dial("tcp", "db:5432")
		if err != nil {
			t.Fatal(err)
		}
		if !blocked(300*time.Millisecond, func() { ch.Write(make([]byte, 4<<20)) }) {
			t.Error("write of 4 MiB not blocked")
		}
	})
	t.Run("peer_eof", func(t *testing.T) {
		_, c := open(t, Faults{PeerEOF: true})
		ch, err := c.Dial("tcp", "db:5432")
		if err != nil {
			t.Fatal(err)
		}
		if n, err := ch.Read(make([]byte, 1)); n != 0 || err != io.EOF {
			t.Errorf("read = %d, %v", n, err)
		}
	})
	t.Run("banner_canary", func(t *testing.T) {
		srv := &Server{NoClientAuth: true, Faults: Faults{Banner: canary}}
		cfg := clientConfig()
		var got string
		cfg.BannerCallback = func(m string) error { got = m; return nil }
		c, err := handshake(startServer(t, srv), cfg, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
		if got != canary {
			t.Errorf("banner %q", got)
		}
	})
	t.Run("close_at_auth", func(t *testing.T) {
		srv := &Server{Password: "pw", Faults: Faults{CloseAtAuth: true}}
		if _, err := handshake(startServer(t, srv), clientConfig(ssh.Password("pw")), 5*time.Second); err == nil {
			t.Fatal("handshake succeeded")
		}
		if got := srv.Counts(); !got.AuthRequested || got.Passwords != 0 {
			t.Errorf("counts = %+v", got)
		}
	})
	t.Run("max_auth_tries", func(t *testing.T) {
		srv := &Server{Password: "pw", MaxAuthTries: 1}
		_, err := handshake(startServer(t, srv), clientConfig(ssh.Password("bad")), 5*time.Second)
		if err == nil || !strings.Contains(err.Error(), "too many authentication failures") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("reject_after_signature", func(t *testing.T) {
		key := newKey(t)
		srv := &Server{AuthorizedKeys: []ssh.PublicKey{key.PublicKey()}, Faults: Faults{RejectAfterSignature: true}}
		var sigs Signatures
		if _, err := handshake(startServer(t, srv), clientConfig(ssh.PublicKeys(sigs.Signer(key))), 5*time.Second); err == nil {
			t.Fatal("key accepted")
		}
		if sigs.Count() != 1 || srv.Counts().Verified != 1 {
			t.Errorf("signatures %d, verified %d", sigs.Count(), srv.Counts().Verified)
		}
	})
	for _, tc := range []struct {
		name      string
		stall     Stall
		requested bool
		passwords int
	}{{"stall_handshake", StallHandshake, false, 0}, {"stall_none_reply", StallNoneReply, true, 0}, {"stall_auth", StallAuth, true, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			srv := &Server{Password: "pw", Faults: Faults{Stall: tc.stall}}
			_, err := handshake(startServer(t, srv), clientConfig(ssh.Password("pw")), 300*time.Millisecond)
			var ne net.Error
			if !errors.As(err, &ne) || !ne.Timeout() {
				t.Errorf("err = %v, want a timeout", err)
			}
			if got := srv.Counts(); got.AuthRequested != tc.requested || got.Passwords != tc.passwords {
				t.Errorf("counts = %+v", got)
			}
		})
	}
	t.Run("corrupt_kexinit", func(t *testing.T) {
		srv := &Server{NoClientAuth: true}
		p := &Proxy{Target: startServer(t, srv), CorruptKEXInit: true}
		addr, err := p.Start()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		_, err = handshake(addr, clientConfig(), 5*time.Second)
		var ne net.Error
		if err == nil || errors.As(err, &ne) && ne.Timeout() {
			t.Errorf("err = %v, want a protocol error", err)
		}
		if p.Accepts() != 1 {
			t.Errorf("accepts = %d", p.Accepts())
		}
	})
}

func TestAgentStub(t *testing.T) {
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	a := &Agent{Keys: []agent.AddedKey{{PrivateKey: k}}}
	path, err := a.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var sigs Signatures
	ag := sigs.Agent(agent.NewClient(c))
	keys, err := ag.List()
	if err != nil || len(keys) != 1 {
		t.Fatalf("list = %v, %v", keys, err)
	}
	if _, err := ag.Sign(keys[0], []byte("data")); err != nil {
		t.Fatal(err)
	}
	if sigs.Count() != 1 || a.Dials() != 1 {
		t.Errorf("signatures %d, dials %d", sigs.Count(), a.Dials())
	}

	stalled := &Agent{Stall: true}
	path, err = stalled.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stalled.Close)
	sc, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()
	if !blocked(200*time.Millisecond, func() { agent.NewClient(sc).List() }) {
		t.Error("stalled agent answered")
	}
}

type leakTB struct {
	testing.TB
	cleanups []func()
	errs     []string
}

func (l *leakTB) Helper()          {}
func (l *leakTB) Cleanup(f func()) { l.cleanups = append(l.cleanups, f) }
func (l *leakTB) Errorf(f string, a ...any) {
	l.errs = append(l.errs, fmt.Sprintf(f, a...))
}

func (l *leakTB) run() {
	for i := len(l.cleanups) - 1; i >= 0; i-- {
		l.cleanups[i]()
	}
}

func TestNoLeaks(t *testing.T) {
	defer func(d time.Duration) { leakWait = d }(leakWait)
	leakWait = 200 * time.Millisecond

	tb := &leakTB{TB: t}
	NoLeaks(tb)
	release := make(chan struct{})
	go func() { <-release }()
	tb.run()
	close(release)
	if len(tb.errs) != 1 || !strings.Contains(tb.errs[0], "goroutine") {
		t.Errorf("leaked goroutine: %q", tb.errs)
	}

	srv := &Server{NoClientAuth: true, Faults: Faults{NeverRead: true}, Targets: map[string]string{"db:5432": "127.0.0.1:1"}}
	c, err := handshake(startServer(t, srv), clientConfig(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	tb = &leakTB{TB: t}
	NoLeaks(tb, srv)
	if _, err := c.Dial("tcp", "db:5432"); err != nil {
		t.Fatal(err)
	}
	tb.run()
	if len(tb.errs) != 1 || !strings.Contains(tb.errs[0], "1 open channel") {
		t.Errorf("leaked channel: %q", tb.errs)
	}

	tb = &leakTB{TB: t}
	NoLeaks(tb)
	tb.run()
	if len(tb.errs) != 0 {
		t.Errorf("clean test reported %q", tb.errs)
	}
}

// The fake bastion is independent of the code it tests: sshtest never
// depends on internal/db, and no non-test package depends on sshtest.
func TestImportFence(t *testing.T) {
	const mod = "github.com/radix29/pgms/"
	cmd := exec.Command("go", "list", "-e", "-f", `{{.ImportPath}}{{range .Deps}} {{.}}{{end}}`, "./...")
	cmd.Dir = filepath.Join("..", "..", "..")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	sc.Buffer(nil, 1<<24)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		for _, d := range f[1:] {
			switch {
			case f[0] == mod+"internal/db/sshtest" && d == mod+"internal/db":
				t.Errorf("sshtest depends on %s", d)
			case f[0] != mod+"internal/db/sshtest" && d == mod+"internal/db/sshtest":
				t.Errorf("non-test package %s depends on sshtest", f[0])
			}
		}
	}
}

// connect opens a pgconn session to the stub at addr with the given
// connection-string settings, dialling through dial when it is not nil.
func connect(t *testing.T, ctx context.Context, conn string, dial pgconn.DialFunc) (*pgconn.PgConn, error) {
	t.Helper()
	cfg, err := pgconn.ParseConfig("user=u dbname=d " + conn)
	if err != nil {
		t.Fatal(err)
	}
	if dial != nil {
		cfg.DialFunc = dial
	}
	return pgconn.ConnectConfig(ctx, cfg)
}

func start(t *testing.T, s *PGStub) string {
	t.Helper()
	addr, err := s.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	host, port, _ := net.SplitHostPort(addr)
	return "host=" + host + " port=" + port
}

// versionQuery is pgmo's version read.
const versionQuery = "SELECT pg_catalog.current_setting('server_version_num')::integer, pg_catalog.current_database()"

// checkSession reads the version over c and ends it.
func checkSession(t *testing.T, ctx context.Context, c *pgconn.PgConn) {
	t.Helper()
	rows, err := c.Exec(ctx, versionQuery).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if got := rows[0].Rows; len(got) != 1 || string(got[0][0]) != "170000" || string(got[0][1]) != "d" {
		t.Errorf("version read = %q, want 170000 and d", got)
	}
	if err := c.Close(ctx); err != nil {
		t.Error(err)
	}
}

func TestPGStubScripts(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	t.Run("startup", func(t *testing.T) {
		s := &PGStub{}
		c, err := connect(t, ctx, start(t, s)+" sslmode=disable default_transaction_read_only=on", nil)
		if err != nil {
			t.Fatal(err)
		}
		checkSession(t, ctx, c)
		if p := s.Startups(); len(p) != 1 || p[0]["user"] != "u" || p[0]["database"] != "d" || p[0]["default_transaction_read_only"] != "on" {
			t.Errorf("startups = %v", p)
		}
	})

	t.Run("tls_accept", func(t *testing.T) {
		cfg, pem, err := SelfSignedTLS()
		if err != nil {
			t.Fatal(err)
		}
		root := filepath.Join(t.TempDir(), "root.crt")
		if err := os.WriteFile(root, pem, 0o600); err != nil {
			t.Fatal(err)
		}
		s := &PGStub{TLS: cfg}
		c, err := connect(t, ctx, start(t, s)+" sslmode=verify-full sslrootcert="+filepath.ToSlash(root), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := c.Conn().(*tls.Conn); !ok {
			t.Errorf("session over %T, want *tls.Conn", c.Conn())
		}
		checkSession(t, ctx, c)
		if s.SSLRequests() != 1 || s.TLSSessions() != 1 {
			t.Errorf("SSL requests %d, TLS sessions %d; want 1 and 1", s.SSLRequests(), s.TLSSessions())
		}
	})

	t.Run("tls_refuse", func(t *testing.T) {
		s := &PGStub{}
		addr := start(t, s)
		if c, err := connect(t, ctx, addr+" sslmode=require", nil); err == nil {
			c.Close(ctx)
			t.Fatal("sslmode=require connected to a stub refusing TLS")
		}
		c, err := connect(t, ctx, addr+" sslmode=prefer", nil)
		if err != nil {
			t.Fatal(err)
		}
		checkSession(t, ctx, c)
		if s.SSLRequests() != 2 || s.TLSSessions() != 0 {
			t.Errorf("SSL requests %d, TLS sessions %d; want 2 and 0", s.SSLRequests(), s.TLSSessions())
		}
	})

	t.Run("handoff", func(t *testing.T) {
		s := &PGStub{}
		t.Cleanup(s.Close)
		dial := func(context.Context, string, string) (net.Conn, error) {
			client, server := net.Pipe()
			go s.Serve(server)
			return client, nil
		}
		c, err := connect(t, ctx, "host=127.0.0.1 sslmode=disable", dial)
		if err != nil {
			t.Fatal(err)
		}
		checkSession(t, ctx, c)
	})

	t.Run("never_answer", func(t *testing.T) {
		s := &PGStub{Script: PGNeverAnswer}
		addr := start(t, s)
		short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		defer cancel()
		if c, err := connect(t, short, addr+" sslmode=disable", nil); err == nil || !errors.Is(err, context.DeadlineExceeded) {
			if c != nil {
				c.Close(ctx)
			}
			t.Fatalf("err = %v, want the deadline", err)
		}
		if len(s.Startups()) != 1 {
			t.Errorf("startups = %v, want the one held", s.Startups())
		}
	})

	t.Run("failure", func(t *testing.T) {
		s := &PGStub{Script: PGFail}
		_, err := connect(t, ctx, start(t, s)+" sslmode=disable", nil)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "28P01" {
			t.Fatalf("err = %v, want 28P01", err)
		}
	})
}

// FakeServer connects through a pipe when transported and a loopback
// listener otherwise, and pgmo reads the stub's version either way.
func TestFakeServer(t *testing.T) {
	for _, transported := range []bool{true, false} {
		stub := &PGStub{}
		defer stub.Close()
		srv, stop, err := FakeServer(t.Context(), "app", transported, stub.Serve)
		if err != nil {
			t.Fatalf("transported %v: %v", transported, err)
		}
		if srv.Transported() != transported || srv.CurrentDatabase() != "app" || srv.Version() != 170000 {
			t.Errorf("transported %v: %v, %q, %d", transported, srv.Transported(), srv.CurrentDatabase(), srv.Version())
		}
		srv.Close()
		stop()
	}
}

// PGFake answers pgmo's version read on both routes, a scripted statement
// with its notice and error, and keeps the connection after an ERROR.
func TestPGFake(t *testing.T) {
	for _, transported := range []bool{true, false} {
		f := &PGFake{Database: "app", Answer: func(sql string) (Reply, bool) {
			if sql == "SELECT bad" {
				return Reply{Before: []pgproto3.BackendMessage{Notice(Canary)}, Err: Error("42501", Canary)}, true
			}
			return Reply{}, false
		}}
		srv, stop, err := FakeServer(t.Context(), "app", transported, f.Serve)
		if err != nil {
			t.Fatalf("transported %v: %v", transported, err)
		}
		var notices []string
		conn, err := srv.OpenSession(t.Context(), "", pgmo.SessionHandlers{OnNotice: func(n *pgconn.Notice) { notices = append(notices, n.Message) }})
		if err != nil {
			t.Fatal(err)
		}
		_, err = conn.Exec(t.Context(), "SELECT bad")
		var pe *pgconn.PgError
		if !errors.As(err, &pe) || pe.Code != "42501" || len(notices) != 1 {
			t.Errorf("transported %v: %v, notices %q", transported, err, notices)
		}
		if _, err := conn.Exec(t.Context(), "SELECT 1"); err != nil {
			t.Errorf("transported %v: after the error: %v", transported, err)
		}
		_ = conn.Close(t.Context())
		srv.Close()
		stop()
	}
}
