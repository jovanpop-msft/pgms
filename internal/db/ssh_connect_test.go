package db

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/pem"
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

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db/sshtest"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// pgxConnect is one real pgconn connect of conn through dial.
func pgxConnect(ctx context.Context, conn string, timeout time.Duration, dial pgconn.DialFunc) error {
	cfg, err := pgconn.ParseConfig(conn)
	if err != nil {
		return err
	}
	cfg.DialFunc, cfg.LookupFunc, cfg.ConnectTimeout = dial, sshLookup, timeout
	c, err := pgconn.ConnectConfig(ctx, cfg)
	if err == nil {
		c.Close(ctx)
	}
	return err
}

// attempts is the ids of the start lines of kind in tr, in order.
func (l *traceLog) attempts(kind string) []string {
	var ids []string
	for _, s := range l.all() {
		if strings.Contains(s, " phase=start ") && strings.Contains(s, " kind="+kind) {
			id, _, _ := strings.Cut(strings.TrimPrefix(s, "ssh: attempt="), " ")
			ids = append(ids, id)
		}
	}
	return ids
}

// failOf is the fail line of attempt id, "" for none.
func (l *traceLog) failOf(id string) string {
	for _, s := range l.fails() {
		if strings.HasPrefix(s, "ssh: attempt="+id+" ") {
			return s
		}
	}
	return ""
}

func wantFail(t *testing.T, tr *traceLog, id string, want ...string) {
	t.Helper()
	line := tr.failOf(id)
	for _, w := range want {
		if !strings.Contains(line, " "+w) {
			t.Errorf("attempt %s: fail line %q lacks %s", id, line, w)
		}
	}
}

// waitFor polls cond for up to 5 s.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("condition not reached")
		}
	}
}

// pinHost adds addr's key to the fixture's known_hosts.
func pinHost(t *testing.T, addr string, key ssh.PublicKey) {
	dir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "pgms", "known_hosts"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(knownhosts.Line([]string{knownhosts.Normalize(addr)}, key) + "\n"); err != nil {
		t.Fatal(err)
	}
}

func (f *tunnelFixture) routeVia(t *testing.T, addr string) {
	h, p := splitAddr(t, addr)
	ssh := *f.conn.SSH
	ssh.Host, ssh.Port = h, p
	f.conn.SSH = &ssh
}

func TestSSHTimeoutBudgets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := &gatedOpener{o: &sshtest.FakeOpener{}, release: make(chan struct{})}
		s := newGenSession(g)
		l := leaseOn(t, s.sshSession, "db", 2*time.Second)
		start := time.Now()
		_, err := l.dial(t.Context(), "tcp", "db:5432")
		if d := time.Since(start); d != 2*time.Second {
			t.Errorf("the budget ended the dial after %v", d)
		}
		wantReason(t, err, ReasonTimeout, SSHPhaseChannel)
		if !errors.Is(SSHCause(err), errSSHBudget) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("budget cause: %v", SSHCause(err))
		}
		op, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		start = time.Now()
		_, err = l.dial(context.WithValue(t.Context(), opKey{}, op), "tcp", "db:5432")
		if d := time.Since(start); d != 500*time.Millisecond {
			t.Errorf("an earlier operation deadline ended the dial after %v", d)
		}
		wantReason(t, err, ReasonTimeout, SSHPhaseChannel)
		close(g.release)
		synctest.Wait()
		for _, ch := range g.o.Opened() {
			ch.ReplyClose()
		}
	})
}

func TestSSHTimeoutReasonPerPhase(t *testing.T) {
	t.Run("core", func(t *testing.T) {
		t.Run("tcp", func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			tr := captureTrace(t)
			r := newAttemptRecorder("connect", sshTraceSink)
			a := r.start("connect", nil)
			d := time.Now()
			_, _, _, err = sshHandshake(t.Context(), a, ln.Addr().String(), "u", &sshCredentials{}, ssh.InsecureIgnoreHostKey(), nil, d)
			wantReason(t, r.commit(err, d), ReasonTimeout, SSHPhaseTCP)
			wantFail(t, tr, a.id, "phase=tcp", "reason=ssh-timeout")
		})
		for _, tc := range []struct {
			name    string
			fault   func(*sshtest.Faults)
			phase   SSHPhase
			reached func(*tunnelFixture, *traceLog) func() bool
		}{
			{"handshake", func(f *sshtest.Faults) { f.Stall = sshtest.StallHandshake }, SSHPhaseHandshake,
				func(_ *tunnelFixture, tr *traceLog) func() bool { return traced(tr, " phase=tcp result=ok") }},
			{"channel", func(f *sshtest.Faults) { f.WithholdOpen = true }, SSHPhaseChannel,
				func(f *tunnelFixture, _ *traceLog) func() bool {
					return func() bool { return f.srv.Counts().Opens == 1 }
				}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newTunnelFixture(t)
				tc.fault(&f.srv.Faults)
				tr := captureTrace(t)
				l := fixtureLease(t, f)
				r := newAttemptRecorder("connect", sshTraceSink)
				_, err := l.dial(armWhen(withRecorder(t.Context(), r), tc.reached(f, tr)), "tcp", f.dbAddr())
				se := wantReason(t, r.commit(err, time.Time{}), ReasonTimeout, tc.phase)
				wantFail(t, tr, se.AttemptID, "phase="+string(tc.phase), "reason=ssh-timeout")
			})
		}
	})
}

func TestSSHHandshakeFailedReason(t *testing.T) {
	t.Run("core", func(t *testing.T) {
		t.Run("no_common_algorithm", func(t *testing.T) {
			f := newTunnelFixture(t)
			addr := kexOnlyServer(t, ssh.InsecureKeyExchangeDH1SHA1, "bogus-kex@example.org")
			pinHost(t, addr, f.srv.HostKeys[0].PublicKey())
			f.routeVia(t, addr)
			_, err := fixtureLease(t, f).dial(t.Context(), "tcp", f.dbAddr())
			se := wantReason(t, err, ReasonHandshakeFailed, SSHPhaseHandshake)
			for _, k := range []string{"neg", "ours", "peer"} {
				if !strings.Contains(fieldsText(se.Fields), k+"=") {
					t.Errorf("no %s field: %s", k, fieldsText(se.Fields))
				}
			}
		})
		t.Run("corrupt_packet", func(t *testing.T) {
			f := newTunnelFixture(t)
			p := &sshtest.Proxy{Target: net.JoinHostPort(f.conn.SSH.Host, strconv.Itoa(f.conn.SSH.Port)), CorruptKEXInit: true}
			addr, err := p.Start()
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			pinHost(t, addr, f.srv.HostKeys[0].PublicKey())
			f.routeVia(t, addr)
			_, err = fixtureLease(t, f).dial(t.Context(), "tcp", f.dbAddr())
			wantReason(t, err, ReasonHandshakeFailed, SSHPhaseHandshake)
		})
	})
}

// kexOnlyServer is a peer that sends its version and a KEXINIT offering
// only kex, then reads until the client leaves.
func kexOnlyServer(t *testing.T, kex ...string) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	payload := ssh.Marshal(struct {
		Cookie                 [16]byte `sshtype:"20"`
		Kex, HostKey           []string
		CipherCS, CipherSC     []string
		MACCS, MACSC           []string
		CompressCS, CompressSC []string
		LangCS, LangSC         []string
		FirstKexFollows        bool
		Reserved               uint32
	}{Kex: kex, HostKey: []string{ssh.KeyAlgoED25519}, CipherCS: []string{"aes128-ctr"}, CipherSC: []string{"aes128-ctr"},
		MACCS: []string{"hmac-sha2-256"}, MACSC: []string{"hmac-sha2-256"}, CompressCS: []string{"none"}, CompressSC: []string{"none"}})
	pad := 8 - (5+len(payload))%8
	if pad < 4 {
		pad += 8
	}
	pkt := binary.BigEndian.AppendUint32(nil, uint32(1+len(payload)+pad))
	pkt = append(append(append(pkt, byte(pad)), payload...), make([]byte, pad)...)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				c.Write(append([]byte("SSH-2.0-kexonly\r\n"), pkt...))
				io.Copy(io.Discard, c)
			}()
		}
	}()
	return ln.Addr().String()
}

func TestPooledDialWithheldChannelReplyBounded(t *testing.T) {
	t.Run("production", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			g := &gatedOpener{o: &sshtest.FakeOpener{}, release: make(chan struct{})}
			s := newGenSession(g)
			l := leaseOn(t, s.sshSession, "db", 2*time.Second)
			acquire, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			start := time.Now()
			// puddle builds a connection on a context the Acquire's cancel
			// does not reach.
			go func() {
				_, err := l.dial(context.WithoutCancel(acquire), "tcp", "db:5432")
				done <- err
			}()
			time.Sleep(100 * time.Millisecond)
			cancel()
			err := <-done
			if d := time.Since(start); d != 2*time.Second {
				t.Errorf("the constructor's dial returned after %v", d)
			}
			wantReason(t, err, ReasonTimeout, SSHPhaseChannel)
			if _, p, _ := s.cur.set.counts(); p != 1 {
				t.Errorf("pending-open %d after the budget, want 1", p)
			}
			close(g.release)
			synctest.Wait()
			for _, ch := range g.o.Opened() {
				ch.ReplyClose()
			}
			synctest.Wait()
			if _, p, _ := s.cur.set.counts(); p != 0 {
				t.Fatalf("pending-open %d after the reply", p)
			}
			c, err := l.dial(t.Context(), "tcp", "db:5432")
			if err != nil {
				t.Fatal(err)
			}
			if a, p, _ := s.cur.set.counts(); a != 1 || p != 0 {
				t.Errorf("second dial: active %d pending %d", a, p)
			}
			c.Close()
			l.release()
			for _, ch := range g.o.Opened()[1:] {
				ch.ReplyClose()
			}
		})
	})
	t.Run("pgx_longer", func(t *testing.T) {
		clearLibpqEnv(t)
		synctest.Test(t, func(t *testing.T) {
			g := &gatedOpener{o: &sshtest.FakeOpener{}, release: make(chan struct{})}
			s := newGenSession(g)
			l := leaseOn(t, s.sshSession, "127.0.0.1", 2*time.Second)
			var live bool
			start := time.Now()
			err := pgxConnect(t.Context(), "host=127.0.0.1 user=pg sslmode=disable", 10*time.Second,
				func(ctx context.Context, n, a string) (net.Conn, error) {
					c, err := l.dial(ctx, n, a)
					live = ctx.Err() == nil
					return c, err
				})
			if d := time.Since(start); d != 2*time.Second || !live {
				t.Errorf("the dial returned after %v, pgx's context live %v", d, live)
			}
			if _, ok := errors.AsType[*SSHError](err); !ok || !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("connect: %v", err)
			}
			if _, p, _ := s.cur.set.counts(); p != 1 {
				t.Errorf("pending-open %d until cleanup, want 1", p)
			}
			close(g.release)
			synctest.Wait()
			for _, ch := range g.o.Opened() {
				ch.ReplyClose()
			}
			l.release()
		})
	})
}

// preferOpener opens a TLS-refusing stub channel first, then on next.
func preferOpener(next func(n int) (ssh.Channel, <-chan *ssh.Request, error)) *scriptOpener {
	stub := &sshtest.PGStub{}
	return &scriptOpener{open: func(n int) (ssh.Channel, <-chan *ssh.Request, error) {
		if n == 0 {
			return stubChannel(stub)
		}
		return next(n)
	}}
}

func TestPooledDialTimeoutClassification(t *testing.T) {
	clearLibpqEnv(t)
	const conn = "host=127.0.0.1 user=pg password=pw sslmode=prefer"
	// run connects through o with pgx's timeout and the operation's
	// deadline at D, and commits the result there.
	run := func(t *testing.T, o channelOpener, pgxTimeout, opTimeout time.Duration, wrap func(pgconn.DialFunc) pgconn.DialFunc) (*traceLog, *SSHError, time.Time) {
		tr := captureTrace(t)
		s := newGenSession(o)
		l := leaseOn(t, s.sshSession, "127.0.0.1", time.Minute)
		r := newAttemptRecorder("connect", sshTraceSink)
		ctx := withRecorder(t.Context(), r)
		d := time.Now().Add(opTimeout)
		if opTimeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithDeadline(ctx, d)
			defer cancel()
		} else {
			d = time.Now().Add(pgxTimeout)
		}
		var dial pgconn.DialFunc = l.dial
		if wrap != nil {
			dial = wrap(dial)
		}
		err := pgxConnect(ctx, conn, pgxTimeout, dial)
		return tr, r.commit(err, d), d
	}
	gated := func() (*gatedOpener, *scriptOpener) {
		g := &gatedOpener{o: &sshtest.FakeOpener{}, release: make(chan struct{})}
		return g, preferOpener(func(int) (ssh.Channel, <-chan *ssh.Request, error) { return g.OpenChannel("direct-tcpip", nil) })
	}
	// finish lets B's held open return and answers its close.
	finish := func(t *testing.T, g *gatedOpener) {
		close(g.release)
		waitFor(t, func() bool { return len(g.o.Opened()) == 1 })
		g.o.Opened()[0].ReplyClose()
	}
	// d: A handed off and refused TLS, B stalls opening → B; e: B's open
	// still held when the boundary commits.
	for _, tc := range []struct {
		name           string
		pgxT, opT      time.Duration
		ctxErrFromDial bool
	}{
		{"d1", 300 * time.Millisecond, 0, true},
		{"d2", 0, 300 * time.Millisecond, false},
		{"e", 0, 300 * time.Millisecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g, o := gated()
				defer finish(t, g)
				var wrap func(pgconn.DialFunc) pgconn.DialFunc
				if tc.ctxErrFromDial {
					wrap = func(dial pgconn.DialFunc) pgconn.DialFunc {
						return func(ctx context.Context, n, a string) (net.Conn, error) {
							c, err := dial(ctx, n, a)
							if err != nil && ctx.Err() != nil {
								return nil, ctx.Err()
							}
							return c, err
						}
					}
				}
				tr, se, _ := run(t, o, tc.pgxT, tc.opT, wrap)
				ids := tr.attempts("channel")
				if len(ids) != 2 || se == nil || se.AttemptID != ids[1] || se.Phase != SSHPhaseChannel || se.Reason != ReasonTimeout {
					t.Fatalf("reported %+v, channels %v\n%s", se, ids, strings.Join(tr.all(), "\n"))
				}
				wantFail(t, tr, ids[1], "phase=channel", "reason=ssh-timeout")
				if n := len(tr.fails()); n != 2 {
					t.Errorf("%d fail lines, want A's and B's", n)
				}
				if len(g.o.Opened()) != 0 {
					t.Error("B's open settled before the commit")
				}
			})
		})
	}
	// Connect's wiring — the recorder and the operation's context in ctx
	// — committed after a pause: A takes TLS and stalls, the operation is
	// cancelled, pgx dials its fallback B after the cancel. A, in progress
	// then, is reported in phase pg.
	t.Run("cancel_fallback", func(t *testing.T) {
		tlsCfg, _, err := sshtest.SelfSignedTLS()
		if err != nil {
			t.Fatal(err)
		}
		stub := &sshtest.PGStub{Script: sshtest.PGNeverAnswer, TLS: tlsCfg}
		t.Cleanup(stub.Close)
		l, _ := fakeLease(t, &scriptOpener{open: func(int) (ssh.Channel, <-chan *ssh.Request, error) { return stubChannel(stub) }}, "127.0.0.1:5432")
		tr := captureTrace(t)
		op, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() {
			for len(stub.Startups()) == 0 && op.Err() == nil {
				time.Sleep(5 * time.Millisecond)
			}
			cancel()
		}()
		r := newAttemptRecorder("connect", sshTraceSink)
		err = pgxConnect(context.WithValue(withRecorder(op, r), opKey{}, op), conn, 0, l.dial)
		time.Sleep(50 * time.Millisecond)
		se := r.commit(err, time.Time{})
		if ids := tr.attempts("channel"); se == nil || len(ids) != 2 || se.AttemptID != ids[0] || se.Phase != SSHPhasePG || se.Reason != ReasonCanceled {
			t.Fatalf("reported %+v, channels %v\n%s", se, ids, strings.Join(tr.all(), "\n"))
		}
	})
	t.Run("f", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			tr := captureTrace(t)
			r := newAttemptRecorder("connect", sshTraceSink)
			a := r.start("channel", nil)
			d := time.Now().Add(time.Second)
			time.Sleep(2 * time.Second)
			a.handoff()
			se := r.commit(context.DeadlineExceeded, d)
			if se.AttemptID != a.id || se.Phase != SSHPhaseChannel || se.Reason != ReasonTimeout {
				t.Errorf("a transition after D counted: %+v", se)
			}
			wantFail(t, tr, a.id, "phase=channel")
		})
	})
	t.Run("g", func(t *testing.T) {
		tr := captureTrace(t)
		s := newGenSession(&sshtest.FakeOpener{})
		l := leaseOn(t, s.sshSession, "127.0.0.1", time.Minute)
		ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
		defer cancel()
		_, err := connectOverTunnel(ctx, fakeOptions(pgmo.SSLModeDisable), l)
		se := wantReason(t, err, ReasonTimeout, SSHPhaseWait)
		if ids := tr.attempts("connect"); len(ids) == 0 || se.AttemptID != ids[0] {
			t.Errorf("reported %s, not the operation: %v", se.AttemptID, ids)
		}
	})
	// h, h': B's open rejected after (h) or before (h') the deadline.
	for _, tc := range []struct {
		name   string
		reject time.Duration
		reason string
		late   bool
	}{
		{"h", 1500 * time.Millisecond, ReasonTimeout, true},
		{"h'", 500 * time.Millisecond, ReasonForwardingRefused, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				o := preferOpener(func(int) (ssh.Channel, <-chan *ssh.Request, error) {
					time.Sleep(tc.reject)
					return nil, nil, &ssh.OpenChannelError{Reason: ssh.Prohibited}
				})
				tr, se, _ := run(t, o, 0, time.Second, nil)
				ids := tr.attempts("channel")
				if len(ids) != 2 || se.AttemptID != ids[1] || se.Reason != tc.reason {
					t.Fatalf("reported %+v, channels %v", se, ids)
				}
				time.Sleep(time.Second)
				synctest.Wait()
				var late bool
				for _, s := range tr.all() {
					late = late || strings.Contains(s, " late=1")
				}
				if late != tc.late {
					t.Errorf("late=1 traced %v, want %v:\n%s", late, tc.late, strings.Join(tr.all(), "\n"))
				}
			})
		})
	}
	t.Run("i", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fo := &sshtest.FakeOpener{}
			o := preferOpener(func(int) (ssh.Channel, <-chan *ssh.Request, error) { return fo.OpenChannel("direct-tcpip", nil) })
			calls := 0
			tr, se, _ := run(t, o, 0, time.Second, func(dial pgconn.DialFunc) pgconn.DialFunc {
				return func(ctx context.Context, n, a string) (net.Conn, error) {
					if calls++; calls == 2 {
						<-ctx.Done()
						time.Sleep(100 * time.Millisecond)
					}
					return dial(ctx, n, a)
				}
			})
			ops := tr.attempts("connect")
			if se.AttemptID != ops[0] || se.Phase != SSHPhaseWait || se.Reason != ReasonTimeout {
				t.Errorf("a deadline between attempts reported %+v, not the operation in wait", se)
			}
			if ids := tr.attempts("channel"); len(ids) == 2 {
				wantFail(t, tr, ids[1], "reason=canceled")
			}
			synctest.Wait()
			for _, ch := range fo.Opened() {
				ch.ReplyClose()
			}
		})
	})
	t.Run("j", func(t *testing.T) {
		stub := &sshtest.PGStub{Script: sshtest.PGNeverAnswer}
		o := &scriptOpener{open: func(int) (ssh.Channel, <-chan *ssh.Request, error) { return stubChannel(stub) }}
		tr := captureTrace(t)
		s := newGenSession(o)
		l := leaseOn(t, s.sshSession, "127.0.0.1", time.Minute)
		r := newAttemptRecorder("connect", sshTraceSink)
		ctx := armWhen(withRecorder(t.Context(), r), func() bool { return len(stub.Startups()) == 1 })
		err := pgxConnect(ctx, "host=127.0.0.1 user=pg sslmode=disable", 0, l.dial)
		se := wantReason(t, r.commit(err, ctx.deadline()), ReasonPGOther, SSHPhasePG)
		wantFail(t, tr, se.AttemptID, "phase=pg", "reason=pg-other")
	})
	// k: pgx's connect timeout, not the caller's, ends a startup that
	// never answers: the terminal dial's deadline is the commit's.
	t.Run("k", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			stub := &sshtest.PGStub{Script: sshtest.PGNeverAnswer}
			o := &scriptOpener{open: func(int) (ssh.Channel, <-chan *ssh.Request, error) { return stubChannel(stub) }}
			tr := captureTrace(t)
			s := newGenSession(o)
			l := leaseOn(t, s.sshSession, "127.0.0.1", time.Minute)
			ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
			defer cancel()
			_, err := connectOverTunnel(ctx, fakeOptions(pgmo.SSLModeDisable), l)
			se := wantReason(t, err, ReasonPGOther, SSHPhasePG)
			wantFail(t, tr, se.AttemptID, "phase=pg", "reason=pg-other")
			synctest.Wait()
		})
	})
	// l: the same at the recorder, the channel ending after the dial's
	// deadline and the commit later still.
	t.Run("l", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newAttemptRecorder("connect", func(string) {})
			r.dialed(time.Now().Add(time.Second))
			a := r.start("channel", nil)
			a.handoff()
			time.Sleep(2 * time.Second)
			a.fail(ReasonPGOther, SSHPhasePG, errors.New("closed"))
			time.Sleep(time.Second)
			if se := wantReason(t, r.commit(context.DeadlineExceeded, time.Time{}), ReasonPGOther, SSHPhasePG); se.AttemptID != a.id {
				t.Errorf("reported %s, want the channel %s", se.AttemptID, a.id)
			}
		})
	})
	// m: pgx's connect timeout before the caller's deadline is the commit's:
	// a candidate between them is late, the attempt in progress reported.
	t.Run("m", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			r := newAttemptRecorder("connect", func(string) {})
			r.dialed(start.Add(time.Second))
			a := r.start("channel", nil)
			time.Sleep(2 * time.Second)
			a.fail(ReasonForwardingRefused, SSHPhaseChannel, errors.New("refused"))
			time.Sleep(2 * time.Second)
			se := r.commit(context.DeadlineExceeded, start.Add(3*time.Second))
			if se == nil || se.AttemptID != a.id || se.Reason != ReasonTimeout || a.late != 1 {
				t.Errorf("committed %v (late %d), want the channel %s timed out, its candidate late", se, a.late, a.id)
			}
		})
	})
	// n: a deadline still ahead, or none, is clamped to the commit.
	t.Run("n", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newAttemptRecorder("connect", func(string) {})
			a := r.start("channel", nil)
			time.Sleep(time.Second)
			if se := wantReason(t, r.commit(context.Canceled, time.Time{}), ReasonCanceled, a.phase); se.AttemptID != a.id {
				t.Errorf("reported %s, want the channel %s", se.AttemptID, a.id)
			}
			r = newAttemptRecorder("connect", func(string) {})
			r.waitAt = time.Now()
			time.Sleep(time.Second)
			se := wantReason(t, r.commit(context.DeadlineExceeded, time.Now().Add(time.Hour)), ReasonTimeout, SSHPhaseWait)
			if !slices.Contains(se.Fields, SSHField{"waited_ms", "1000"}) {
				t.Errorf("fields %v, want waited_ms=1000", se.Fields)
			}
		})
	})
}

func TestDialErrorNotNormalizedByPgx(t *testing.T) {
	clearLibpqEnv(t)
	check := func(t *testing.T, err error, reason string) {
		var ne net.Error
		if errors.As(err, &ne) {
			t.Errorf("pgx normalized the dial error to %T: %v", ne, err)
		}
		if se, ok := errors.AsType[*SSHError](err); !ok || se.Reason != reason {
			t.Errorf("connect: %v, want %s kept", err, reason)
		}
	}
	t.Run("forwarding_refused", func(t *testing.T) {
		s := newGenSession(&sshtest.FakeOpener{Err: &ssh.OpenChannelError{Reason: ssh.Prohibited}})
		l := leaseOn(t, s.sshSession, "127.0.0.1", time.Minute)
		check(t, pgxConnect(t.Context(), "host=127.0.0.1 user=pg sslmode=disable", 0, l.dial), ReasonForwardingRefused)
	})
	t.Run("budget", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			g := &gatedOpener{o: &sshtest.FakeOpener{}, release: make(chan struct{})}
			s := newGenSession(g)
			l := leaseOn(t, s.sshSession, "127.0.0.1", time.Second)
			check(t, pgxConnect(t.Context(), "host=127.0.0.1 user=pg sslmode=disable", 0, l.dial), ReasonTimeout)
			close(g.release)
			synctest.Wait()
			for _, ch := range g.o.Opened() {
				ch.ReplyClose()
			}
		})
	})
}

func TestSSHErrorIsContextSentinels(t *testing.T) {
	for _, tc := range []struct {
		cause              error
		deadline, canceled bool
	}{
		{errSSHBudget, true, false},
		{context.DeadlineExceeded, true, false},
		{context.Canceled, false, true},
		{errors.New("x"), false, false},
	} {
		se := newSSHError(ReasonTimeout, SSHPhaseChannel, tc.cause)
		if errors.Is(se, context.DeadlineExceeded) != tc.deadline || errors.Is(se, context.Canceled) != tc.canceled {
			t.Errorf("%v: Is deadline %v, canceled %v", tc.cause, errors.Is(se, context.DeadlineExceeded), errors.Is(se, context.Canceled))
		}
		var ne net.Error
		if errors.As(se, &ne) || errors.Unwrap(se) != nil {
			t.Errorf("%v: a net.Error or unwrappable", tc.cause)
		}
	}
}

func TestSSHConnectFailureCleanupBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := &gatedOpener{o: &sshtest.FakeOpener{}, release: make(chan struct{})}
		s := newGenSession(g)
		l := leaseOn(t, s.sshSession, "127.0.0.1", time.Minute)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		start := time.Now()
		if _, err := connectOverTunnel(ctx, fakeOptions(pgmo.SSLModeDisable), l); err == nil {
			t.Fatal("a held dial connected")
		}
		if d := time.Since(start); d != time.Second {
			t.Errorf("the failed connect returned after %v, not at its deadline", d)
		}
		sshCleanups.Lock()
		fenced := len(sshCleanups.open)
		sshCleanups.Unlock()
		if fenced == 0 {
			t.Error("the failed connect's release is not under AwaitSSHCleanups' fence")
		}
		time.Sleep(sshCleanupDeadline)
		synctest.Wait()
		s.mu.Lock()
		leases := s.leases
		s.mu.Unlock()
		if leases != 0 {
			t.Error("the lease outlived sshCleanupDeadline after the failed connect")
		}
		close(g.release)
		synctest.Wait()
		for _, ch := range g.o.Opened() {
			ch.ReplyClose()
		}
	})
}

func TestPGStartupFailureAfterMultipleChannelAttempts(t *testing.T) {
	t.Run("core", func(t *testing.T) {
		fail := &sshtest.PGStub{Script: sshtest.PGFail}
		o := preferOpener(func(int) (ssh.Channel, <-chan *ssh.Request, error) { return stubChannel(fail) })
		l, _ := fakeLease(t, o, "127.0.0.1:5432")
		tr := captureTrace(t)
		_, err := connectOverTunnel(t.Context(), fakeOptions(pgmo.SSLModePrefer), l)
		se := wantReason(t, err, ReasonPGAuth, SSHPhasePG)
		ids := tr.attempts("channel")
		if len(ids) != 2 || se.AttemptID != ids[1] {
			t.Fatalf("reported %s, channels %v", se.AttemptID, ids)
		}
		wantFail(t, tr, ids[0], "phase=pg", "reason=pg-other")
		wantFail(t, tr, ids[1], "phase=pg", "reason=pg-auth")
	})
	// The terminal branch of pgx's joined error is B's, never A's refusal
	// that errors.As would find first.
	t.Run("refused_then", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			b      func() (ssh.Channel, <-chan *ssh.Request, error)
			reason string
			phase  SSHPhase
		}{
			{"pg_auth", func() (ssh.Channel, <-chan *ssh.Request, error) {
				return stubChannel(&sshtest.PGStub{Script: sshtest.PGFail})
			}, ReasonPGAuth, SSHPhasePG},
			{"refused", func() (ssh.Channel, <-chan *ssh.Request, error) {
				return nil, nil, &ssh.OpenChannelError{Reason: ssh.ConnectionFailed}
			}, ReasonTargetUnreachable, SSHPhaseChannel},
		} {
			t.Run(tc.name, func(t *testing.T) {
				o := &scriptOpener{open: func(n int) (ssh.Channel, <-chan *ssh.Request, error) {
					if n == 0 {
						return nil, nil, &ssh.OpenChannelError{Reason: ssh.Prohibited}
					}
					return tc.b()
				}}
				l, _ := fakeLease(t, o, "127.0.0.1:5432")
				tr := captureTrace(t)
				_, err := connectOverTunnel(t.Context(), fakeOptions(pgmo.SSLModePrefer), l)
				se := wantReason(t, err, tc.reason, tc.phase)
				if ids := tr.attempts("channel"); len(ids) != 2 || se.AttemptID != ids[1] {
					t.Fatalf("reported %s, channels %v", se.AttemptID, ids)
				}
			})
		}
	})
	t.Run("sasl_retry", func(t *testing.T) {
		fail, ok := &sshtest.PGStub{Script: sshtest.PGFail}, &sshtest.PGStub{}
		for _, tc := range []struct {
			name   string
			retry  func() (ssh.Channel, <-chan *ssh.Request, error)
			timout time.Duration
			ok     bool
			first  string // the first channel's fail line
			second string // the retry channel's, "" for none
		}{
			{"accepted", func() (ssh.Channel, <-chan *ssh.Request, error) { return stubChannel(ok) }, 0, true, "reason=pg-other", ""},
			{"refused", func() (ssh.Channel, <-chan *ssh.Request, error) { return stubChannel(fail) }, 0, false, "reason=pg-other", "reason=pg-auth"},
			{"D139", func() (ssh.Channel, <-chan *ssh.Request, error) {
				return nil, nil, &ssh.OpenChannelError{Reason: ssh.ResourceShortage}
			}, 0, false, "reason=pg-auth", "reason=ssh-channel-refused"},
			{"D143", func() (ssh.Channel, <-chan *ssh.Request, error) {
				time.Sleep(time.Minute)
				return nil, nil, errors.New("late")
			}, time.Second, false, "reason=pg-auth", "phase=channel reason=ssh-timeout"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					o := &scriptOpener{open: func(n int) (ssh.Channel, <-chan *ssh.Request, error) {
						if n == 0 {
							return stubChannel(fail)
						}
						return tc.retry()
					}}
					s := newGenSession(o)
					l := leaseOn(t, s.sshSession, "127.0.0.1", time.Minute)
					tr := captureTrace(t)
					opts := fakeOptions(pgmo.SSLModeDisable)
					opts.Password = "\ufb01" // SASLprep folds it: pgmo retries a 28P01
					ctx := t.Context()
					if tc.timout > 0 {
						var cancel context.CancelFunc
						ctx, cancel = context.WithTimeout(ctx, tc.timout)
						defer cancel()
					}
					srv, err := connectOverTunnel(ctx, opts, l)
					ids := tr.attempts("channel")
					if len(ids) < 2 {
						t.Fatalf("%d channel attempts, want the retry's: %v", len(ids), err)
					}
					if tc.ok {
						if err != nil {
							t.Fatal(err)
						}
						srv.Close()
					} else {
						se := wantReason(t, err, ReasonPGAuth, SSHPhasePG)
						want := ids[0]
						if tc.second == "reason=pg-auth" {
							want = ids[1]
						}
						if se.AttemptID != want {
							t.Errorf("reported %s, want %s of %v", se.AttemptID, want, ids)
						}
					}
					wantFail(t, tr, ids[0], strings.Fields(tc.first)...)
					if tc.second != "" {
						wantFail(t, tr, ids[1], strings.Fields(tc.second)...)
					} else if line := tr.failOf(ids[1]); line != "" {
						t.Errorf("the accepted retry failed: %s", line)
					}
					time.Sleep(2 * time.Minute)
				})
			})
		}
	})
}

func TestTLSOnlyFailureReportsHandedOffChannel(t *testing.T) {
	stub := &sshtest.PGStub{}
	cfg, _, err := sshtest.SelfSignedTLS()
	if err != nil {
		t.Fatal(err)
	}
	stub.TLS = cfg
	o := &scriptOpener{open: func(int) (ssh.Channel, <-chan *ssh.Request, error) { return stubChannel(stub) }}
	l, _ := fakeLease(t, o, "127.0.0.1:5432")
	tr := captureTrace(t)
	_, err = connectOverTunnel(t.Context(), fakeOptions(pgmo.SSLModeVerifyFull), l)
	se := wantReason(t, err, ReasonPGTLS, SSHPhasePG)
	if ids := tr.attempts("channel"); len(ids) == 0 || se.AttemptID != ids[len(ids)-1] {
		t.Errorf("reported %s, channels %v", se.AttemptID, ids)
	}
	if n := len(stub.Startups()); n != 0 {
		t.Errorf("%d StartupMessages before the TLS failure", n)
	}
}

// A driver error on a connection the SSH route made reaches its caller
// rendered: the route installs pgmo's error mapper at connect (D158).
func TestSSHRouteMapsDriverErrors(t *testing.T) {
	f := newTunnelFixture(t)
	c, err := Connect(t.Context(), f.conn, RoleQuery)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	f.stub.Close()
	_, err = c.Server.Querier().Exec(t.Context(), "SELECT 1")
	if _, ok := errors.AsType[*RenderedError](err); !ok || strings.Contains(err.Error(), "127.0.0.1") {
		t.Errorf("err %v (%T), want it rendered", err, err)
	}
}

func TestSSHServerVersionToken(t *testing.T) {
	for _, tc := range []struct{ version, want string }{
		{"SSH-2.0-OpenSSH_9.6p1 Ubuntu-3ubuntu13.5", "server_version=OpenSSH_9.6p1"},
		{"SSH-2.0-CANARYsecret_1.0", "server_version=other"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			f := newTunnelFixture(t)
			srv := &sshtest.Server{HostKeys: f.srv.HostKeys, Version: tc.version, User: "u",
				AuthorizedKeys: f.srv.AuthorizedKeys, Targets: f.srv.Targets}
			addr, err := srv.Start()
			if err != nil {
				t.Fatal(err)
			}
			defer srv.Close()
			pinHost(t, addr, f.srv.HostKeys[0].PublicKey())
			f.routeVia(t, addr)
			tr := captureTrace(t)
			if _, err := fixtureLease(t, f).dial(t.Context(), "tcp", f.dbAddr()); err != nil {
				t.Fatal(err)
			}
			text := strings.Join(tr.all(), "\n")
			if !strings.Contains(text, tc.want) || strings.Contains(text, "CANARY") || strings.Contains(text, "Ubuntu") {
				t.Errorf("want %s, comment cut:\n%s", tc.want, text)
			}
		})
	}
}

// TestSSHPhaseFields: the tcp, channel and wait lines carry their
// contract fields (contracts/ssh-trace.md § Fields per phase).
func TestSSHPhaseFields(t *testing.T) {
	t.Run("tcp", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		ln.Close()
		tr := captureTrace(t)
		r := newAttemptRecorder("connect", sshTraceSink)
		a := r.start("connect", nil)
		_, _, _, err = sshHandshake(t.Context(), a, addr, "u", &sshCredentials{}, ssh.InsecureIgnoreHostKey(), nil, time.Now().Add(5*time.Second))
		r.commit(err, time.Time{})
		wantFail(t, tr, a.id, "phase=tcp", "reason=ssh-unreachable", "addr="+addr, "err=refused")

		f := newTunnelFixture(t)
		c, err := Connect(t.Context(), f.conn, RoleQuery)
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
		if !slices.ContainsFunc(tr.all(), func(l string) bool {
			return strings.Contains(l, " phase=tcp result=ok ") && strings.Contains(l, " ip=127.0.0.1")
		}) {
			t.Error("no tcp ok line with ip")
		}
		if !slices.ContainsFunc(tr.all(), func(l string) bool {
			return strings.Contains(l, " kind=channel ") && strings.Contains(l, " slots=0/0/0")
		}) {
			t.Error("no channel line with slots")
		}
	})
	for _, c := range []struct {
		name, deadline string
		caller         time.Duration
	}{{"connect", "connect", time.Second}, {"budget", "budget", time.Hour}} {
		t.Run("wait_"+c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tr := captureTrace(t)
				fs := newFailingSession()
				fs.run = make(chan struct{})
				l := leaseOn(t, fs.sshSession, "db", 2*time.Second)
				ctx, cancel := context.WithTimeout(t.Context(), c.caller)
				defer cancel()
				_, err := l.dial(ctx, "tcp", "db:5432")
				se := wantReason(t, err, ReasonTimeout, SSHPhaseWait)
				waited := min(c.caller, 2*time.Second).Milliseconds()
				wantFail(t, tr, se.AttemptID, "phase=wait", "waited_ms="+strconv.FormatInt(waited, 10), "deadline="+c.deadline)
				close(fs.run)
				synctest.Wait()
				for _, l := range tr.all() {
					if strings.Contains(l, "waited_ms=") && !strings.Contains(l, "attempt="+se.AttemptID+" ") {
						t.Errorf("waited_ms off the operation's attempt: %q", l)
					}
				}
			})
		})
	}
	// slots: an open still pending is counted on the next channel line.
	t.Run("slots_pending", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			tr := captureTrace(t)
			gate, fo := make(chan struct{}), &sshtest.FakeOpener{}
			o := &scriptOpener{open: func(n int) (ssh.Channel, <-chan *ssh.Request, error) {
				if n == 0 {
					<-gate
					return nil, nil, &ssh.OpenChannelError{Reason: ssh.ConnectionFailed}
				}
				return fo.OpenChannel("direct-tcpip", nil)
			}}
			l, _ := fakeLease(t, o, "db:5432")
			go l.dial(t.Context(), "tcp", "db:5432")
			synctest.Wait()
			c, err := l.dial(t.Context(), "tcp", "db:5432")
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(tr.all(), func(l string) bool {
				return strings.Contains(l, " kind=channel ") && strings.HasSuffix(l, " slots=0/1/0")
			}) {
				t.Errorf("no channel line with slots=0/1/0:\n%s", strings.Join(tr.all(), "\n"))
			}
			close(gate)
			c.Close()
			fs := fo.Opened()
			fs[0].ReplyClose()
			synctest.Wait()
		})
	})
	// waited_ms counts from the operation's first wait.
	t.Run("wait_first", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fs := newFailingSession()
			fs.run = make(chan struct{})
			l := leaseOn(t, fs.sshSession, "db", time.Hour)
			r := newAttemptRecorder("connect", func(string) {})
			for range 2 {
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				fs.current(ctx, r, time.Hour)
				cancel()
			}
			se := wantReason(t, r.commit(context.DeadlineExceeded, time.Now()), ReasonTimeout, SSHPhaseWait)
			if !slices.Contains(se.Fields, SSHField{"waited_ms", "2000"}) {
				t.Errorf("fields %v, want waited_ms=2000", se.Fields)
			}
			l.release()
			close(fs.run)
			synctest.Wait()
		})
	})
}

// tunnelFixture is a bastion (sshtest.Server) forwarding to a PostgreSQL
// stub, and the SSH profile that reaches the stub through it. The
// profile's database address is a counting sshtest.Proxy in front of the
// same stub, so a direct dial shows in Proxy.Accepts.
type tunnelFixture struct {
	srv    *sshtest.Server
	stub   *sshtest.PGStub
	direct *sshtest.Proxy
	conn   config.Connection
}

// newTunnelFixture starts the fixture in an isolated home and config
// directory: the key file is private and the bastion's host keys are pinned
// in pgMS's own store, so the connect needs no prompt.
func newTunnelFixture(t *testing.T) *tunnelFixture {
	t.Helper()
	home := clearLibpqEnv(t)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("USERPROFILE", home)
	f := &tunnelFixture{stub: &sshtest.PGStub{}}
	stubAddr, err := f.stub.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.stub.Close)
	f.direct = &sshtest.Proxy{Target: stubAddr}
	dbAddr, err := f.direct.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.direct.Close)

	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(k)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(k, "")
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(home, "id_ed25519")
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}

	_, h0, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostKey, err := ssh.NewSignerFromKey(h0)
	if err != nil {
		t.Fatal(err)
	}
	f.srv = &sshtest.Server{HostKeys: []ssh.Signer{hostKey}, User: "u",
		AuthorizedKeys: []ssh.PublicKey{signer.PublicKey()},
		Targets:        map[string]string{dbAddr: stubAddr}}
	sshAddr, err := f.srv.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.srv.Close)

	cfgDir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(cfgDir, "pgms", "known_hosts")
	if err := os.MkdirAll(filepath.Dir(store), 0o700); err != nil {
		t.Fatal(err)
	}
	pin := knownhosts.Line([]string{knownhosts.Normalize(sshAddr)}, hostKey.PublicKey()) + "\n"
	if err := os.WriteFile(store, []byte(pin), 0o600); err != nil {
		t.Fatal(err)
	}

	dbHost, dbPort := splitAddr(t, dbAddr)
	sshHost, sshPort := splitAddr(t, sshAddr)
	f.conn = config.Connection{Name: "tunnel", AuthMethod: config.AuthPassword,
		Host: dbHost, Port: dbPort, Database: "postgres", User: "pg", Password: "pw", SSLMode: "prefer",
		SSH:      &config.SSHSettings{Host: sshHost, Port: sshPort, User: "u", Auth: config.SSHAuthKey, KeyFile: keyFile},
		RecordID: "tunnel-fixture", SSHState: config.SSHStateValid}
	return f
}

// armedCtx is a context whose deadline passes once the phase under test
// is reached, so a slow login on a loaded machine is not what times out.
type armedCtx struct {
	context.Context
	done chan struct{}
	once sync.Once
	at   time.Time
}

// armWhen is ctx past its deadline once cond holds, polled; it fires
// regardless after 10s so a test never hangs on it.
func armWhen(ctx context.Context, cond func() bool) *armedCtx {
	c := &armedCtx{Context: ctx, done: make(chan struct{})}
	go func() {
		for end := time.Now().Add(10 * time.Second); !cond() && time.Now().Before(end); {
			time.Sleep(5 * time.Millisecond)
		}
		c.fire()
	}()
	return c
}

func (c *armedCtx) fire()                 { c.once.Do(func() { c.at = time.Now(); close(c.done) }) }
func (c *armedCtx) Done() <-chan struct{} { return c.done }

// deadline is when c expired: the D a commit after it applies. The
// commit's own clock is later, past the attempt's close on a loaded machine.
func (c *armedCtx) deadline() time.Time { <-c.done; return c.at }
func (c *armedCtx) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// traced reports whether a line of tr contains every part.
func traced(tr *traceLog, parts ...string) func() bool {
	return func() bool {
		return slices.ContainsFunc(tr.all(), func(l string) bool {
			for _, p := range parts {
				if !strings.Contains(l, p) {
					return false
				}
			}
			return true
		})
	}
}

func splitAddr(t *testing.T, addr string) (string, int) {
	t.Helper()
	h, p, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(p)
	if err != nil {
		t.Fatal(err)
	}
	return h, n
}

// TestTunnelNoLeaks: a connection through the tunnel, opened and closed,
// leaves no goroutine and no open channel behind, and nothing dials the
// database address directly. Red until the tunnel exists (T064/T065):
// today Connect dials the database address itself.
func TestTunnelNoLeaks(t *testing.T) {
	f := newTunnelFixture(t)
	sshtest.NoLeaks(t, f.srv)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sc, err := Connect(ctx, f.conn, RoleQuery)
	if err == nil {
		sc.Close()
	}
	if n := f.direct.Accepts(); n != 0 {
		t.Errorf("%d direct dials to the database address", n)
	}
	if c := f.srv.Counts(); c.Opens == 0 || c.PGDials == 0 || len(f.stub.Startups()) == 0 {
		t.Errorf("not tunnelled: %+v, %d startups", c, len(f.stub.Startups()))
	}
	var forbidden []string
	for _, r := range f.srv.Forbidden() {
		forbidden = append(forbidden, r.Type)
	}
	if len(forbidden) > 0 {
		t.Errorf("forbidden requests: %s", strings.Join(forbidden, ", "))
	}
	if err != nil {
		t.Errorf("Connect: %v", err)
	}
}

// ClusterKey tells one database address apart by its route: the backup
// history of a server through one bastion is not another's, nor the direct
// one's, which stays HEAD's key.
func TestClusterKeyKeepsRoute(t *testing.T) {
	direct := &ServerConn{Opts: config.Connection{Host: "localhost", Port: 5432}}
	via := func(bastion string) *ServerConn {
		sc := &ServerConn{Opts: direct.Opts}
		sc.Opts.SSH = &config.SSHSettings{Host: bastion, Port: 22, User: "ops", Auth: config.SSHAuthPassword}
		return sc
	}
	a, b := via("a.example.com").ClusterKey(), via("b.example.com").ClusterKey()
	if d := direct.ClusterKey(); d != config.InstanceKey("localhost", 5432) || a == b || a == d || b == d {
		t.Errorf("direct %q, via A %q, via B %q", d, a, b)
	}
}
