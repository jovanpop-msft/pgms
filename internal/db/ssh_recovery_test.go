package db

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db/sshtest"
	"golang.org/x/crypto/ssh"
)

// fakeKeepAlive is a connection whose global requests the test answers.
type fakeKeepAlive struct {
	mu      sync.Mutex
	at      []time.Time
	replies chan bool // false: no reply ever
	gone    chan struct{}
}

func newFakeKeepAlive() *fakeKeepAlive {
	return &fakeKeepAlive{replies: make(chan bool, 16), gone: make(chan struct{})}
}

func (k *fakeKeepAlive) SendRequest(name string, wantReply bool, _ []byte) (bool, []byte, error) {
	if name != "keepalive@openssh.com" || !wantReply {
		return false, nil, errors.New("not a keep-alive")
	}
	k.mu.Lock()
	k.at = append(k.at, time.Now())
	k.mu.Unlock()
	select {
	case ok := <-k.replies:
		if ok {
			return false, nil, nil
		}
		<-k.gone
	case <-k.gone:
	}
	return false, nil, errors.New("closed")
}

func (k *fakeKeepAlive) sent() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.at)
}

func TestSSHKeepAliveRetire(t *testing.T) {
	t.Run("interval_30s", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			g, k := newSSHGen(&sshtest.FakeOpener{}), newFakeKeepAlive()
			defer close(k.gone)
			go g.keepAlive(k)
			for i := range 2 {
				time.Sleep(sshKeepAliveInterval - time.Millisecond)
				synctest.Wait()
				if k.sent() != i {
					t.Fatalf("keep-alive %d sent before 30 s", i+1)
				}
				time.Sleep(time.Millisecond)
				synctest.Wait()
				if k.sent() != i+1 {
					t.Fatalf("keep-alive %d not sent at 30 s", i+1)
				}
				k.replies <- true
			}
			g.retire()
		})
	})
	t.Run("missed_reply_retires_15s", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var s traceLines
			o := &sshtest.FakeOpener{}
			g, k := newSSHGen(o), newFakeKeepAlive()
			defer close(k.gone)
			g.attempt = newAttemptRecorder("connect", s.sink).start("connect", nil)
			c, err := g.set.open(t.Context(), "db:5432", nil)
			if err != nil {
				t.Fatal(err)
			}
			go g.keepAlive(k)
			k.replies <- false
			time.Sleep(sshKeepAliveInterval + sshKeepAliveTimeout - time.Millisecond)
			synctest.Wait()
			if g.set.isRetired() {
				t.Fatal("retired before the reply was 15 s late")
			}
			time.Sleep(time.Millisecond)
			synctest.Wait()
			if !g.set.isRetired() {
				t.Fatal("live 15 s after an unanswered keep-alive")
			}
			if _, err := c.Read(make([]byte, 1)); !errors.As(err, new(*TunnelRetiredError)) {
				t.Errorf("adapter read after the retire: %v", err)
			}
			text := strings.Join(s.lines, "\n")
			gen := " gen=" + strconv.FormatUint(g.id, 10)
			if !strings.Contains(text, "phase=session result=ok dur_ms=45000 event=keepalive-miss"+gen) ||
				!strings.Contains(text, "event=retire cause=keepalive"+gen) {
				t.Errorf("trace:\n%s", text)
			}
			for _, ch := range o.Opened() {
				ch.ReplyClose()
			}
		})
	})
	t.Run("single_redial", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			k := newFakeKeepAlive()
			defer close(k.gone)
			o := &sshtest.FakeOpener{}
			// The redial holds until every operation waits, so a login of
			// each, were there no single flight, would be in progress too.
			release := make(chan struct{})
			var logins atomic.Int32
			s := &sshSession{connect: func(context.Context, *AttemptRecorder, time.Time) (*sshGen, error) {
				n := logins.Add(1)
				if n > 1 {
					<-release
				}
				g := newSSHGen(o)
				if n == 1 {
					go g.keepAlive(k)
				}
				return g, nil
			}}
			l := leaseOn(t, s, "db", time.Minute)
			if _, err := s.current(t.Context(), newAttemptRecorder("connect", func(string) {}), time.Minute); err != nil {
				t.Fatal(err)
			}
			time.Sleep(sshKeepAliveInterval + sshKeepAliveTimeout)
			synctest.Wait()
			var wg sync.WaitGroup
			for range 8 {
				wg.Go(func() {
					if c, err := l.dial(t.Context(), "tcp", "db:5432"); err == nil {
						c.Close()
					}
				})
			}
			synctest.Wait()
			close(release)
			wg.Wait()
			if n := logins.Load(); n != 2 {
				t.Errorf("%d logins, want the first and one redial for 8 operations", n)
			}
			synctest.Wait()
			for _, ch := range o.Opened() {
				ch.ReplyClose()
			}
		})
	})
}

// failingSession is a session whose logins fail until ok, at the times
// logged.
type failingSession struct {
	*sshSession
	mu     sync.Mutex
	at     []time.Duration
	ok     bool
	run    chan struct{} // non-nil: each login waits for it
	reason string        // a failed login's, ssh-unreachable when empty
	as     *SSHError     // a failed login's typed refusal, overriding reason
	ctx    []context.Context
	ops    []*sshtest.FakeOpener
}

// replyClose answers the CLOSE of every channel its generations opened.
func (fs *failingSession) replyClose() {
	synctest.Wait()
	for _, o := range fs.ops {
		for _, ch := range o.Opened() {
			ch.ReplyClose()
		}
	}
	synctest.Wait()
}

func newFailingSession() *failingSession {
	fs := &failingSession{}
	start := time.Now()
	fs.sshSession = &sshSession{connect: func(ctx context.Context, r *AttemptRecorder, _ time.Time) (*sshGen, error) {
		fs.mu.Lock()
		fs.at = append(fs.at, time.Since(start))
		fs.ctx = append(fs.ctx, ctx)
		run, ok, reason, as := fs.run, fs.ok, fs.reason, fs.as
		fs.mu.Unlock()
		if run != nil {
			<-run
		}
		if ok {
			o := &sshtest.FakeOpener{}
			fs.mu.Lock()
			fs.ops = append(fs.ops, o)
			fs.mu.Unlock()
			return newSSHGen(o), nil
		}
		if as != nil {
			return nil, r.start("connect", nil).failAs(as)
		}
		if reason == "" {
			reason = ReasonUnreachable
		}
		return nil, r.start("connect", nil).fail(reason, SSHPhaseTCP, errors.New("refused"))
	}}
	return fs
}

// retiringOpener retires its generation during every open, failing the
// open with err: a closed client's plain EOF when nil.
type retiringOpener struct {
	g     *sshGen
	opens *int
	err   error
}

func (o *retiringOpener) OpenChannel(string, []byte) (ssh.Channel, <-chan *ssh.Request, error) {
	*o.opens++
	o.g.retire()
	if o.err != nil {
		return nil, nil, o.err
	}
	return nil, nil, io.EOF
}

// TestRetiredDuringOpenRedialsOnce: a generation retired while its channel
// opens is redialled once, however its open failed; a second retirement
// ends the dial.
func TestRetiredDuringOpenRedialsOnce(t *testing.T) {
	for _, rejected := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			logins, opens := 0, 0
			s := &sshSession{connect: func(context.Context, *AttemptRecorder, time.Time) (*sshGen, error) {
				logins++
				o := &retiringOpener{opens: &opens}
				if rejected {
					o.err = &ssh.OpenChannelError{Reason: ssh.Prohibited}
				}
				o.g = newSSHGen(o)
				return o.g, nil
			}}
			l := leaseOn(t, s, "db", time.Minute)
			_, err := l.dial(t.Context(), "tcp", "db:5432")
			if rejected {
				// The server's typed rejection wins over the retirement.
				if reasonOf(err) != ReasonForwardingRefused || logins != 1 {
					t.Fatalf("rejected: %v after %d logins", err, logins)
				}
				return
			}
			if !errors.As(SSHCause(err), new(*TunnelRetiredError)) || logins != 2 || opens != 2 {
				t.Fatalf("dial: %v after %d logins, %d opens; want retired after 2 of each", err, logins, opens)
			}
		})
	}
}

func TestRedialSingleFlightBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fs := newFailingSession()
		fs.run = make(chan struct{})
		l := leaseOn(t, fs.sshSession, "db", 10*time.Minute)
		// Concurrent operations during an outage share one login.
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() { l.dial(t.Context(), "tcp", "db:5432") })
		}
		synctest.Wait()
		fs.mu.Lock()
		close(fs.run)
		fs.run = nil
		fs.mu.Unlock()
		wg.Wait()
		if len(fs.at) != 1 {
			t.Fatalf("%d logins for 8 concurrent operations", len(fs.at))
		}
		for range 7 {
			l.dial(t.Context(), "tcp", "db:5432")
		}
		want := []time.Duration{0, 1, 3, 7, 15, 31, 61, 91}
		for i, at := range fs.at {
			if at != want[i]*time.Second {
				t.Errorf("login %d at %v, want %v (backoff 1, 2, 4 … 30 s)", i, at, want[i]*time.Second)
			}
		}
		// A success resets the backoff.
		fs.ok = true
		c, err := l.dial(t.Context(), "tcp", "db:5432")
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
		fs.cur.retire()
		before := len(fs.at)
		start := time.Now()
		if c, err = l.dial(t.Context(), "tcp", "db:5432"); err != nil || time.Since(start) != 0 || len(fs.at) != before+1 {
			t.Errorf("redial after a success waited %v: %v", time.Since(start), err)
		} else {
			c.Close()
		}
		fs.replyClose()
	})
	// At the backoff cap a login still gets the whole budget once its wait
	// ends, so the session recovers.
	t.Run("recovers_at_cap", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fs := newFailingSession()
			l := leaseOn(t, fs.sshSession, "db", connectTimeout)
			for range 10 {
				l.dial(t.Context(), "tcp", "db:5432")
			}
			synctest.Wait()
			fs.mu.Lock()
			fs.ok = true
			fs.mu.Unlock()
			for i := range 3 {
				time.Sleep(time.Hour)
				c, err := l.dial(t.Context(), "tcp", "db:5432")
				if err != nil {
					t.Fatalf("dial %d an hour after the outage: %v", i, err)
				}
				c.Close()
				fs.cur.retire()
			}
			fs.replyClose()
		})
	})
	// After a success the next outage's backoff starts again at 1 s.
	t.Run("reset_after_success", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			tr := captureTrace(t)
			fs := newFailingSession()
			l := leaseOn(t, fs.sshSession, "db", time.Minute)
			setOK := func(ok bool) { fs.mu.Lock(); fs.ok = ok; fs.mu.Unlock() }
			dial := func() {
				if c, err := l.dial(t.Context(), "tcp", "db:5432"); err == nil {
					c.Close()
					fs.cur.retire()
				}
			}
			setOK(true)
			dial()
			g1 := fs.cur.id
			setOK(false)
			dial()
			setOK(true)
			dial()
			g2 := fs.cur.id
			setOK(false)
			dial()
			dial()
			var redials []string
			for _, s := range tr.all() {
				if _, ev, ok := strings.Cut(s, " event=redial "); ok {
					redials = append(redials, ev)
				}
			}
			gen1, gen2 := "gen="+strconv.FormatUint(g1, 10), "gen="+strconv.FormatUint(g2, 10)
			want := []string{gen1, gen1 + " backoff_ms=1000", gen2, gen2 + " backoff_ms=1000"}
			if !slices.Equal(redials, want) {
				t.Errorf("redial events %q, want %q", redials, want)
			}
			fs.replyClose()
		})
	})
	// A login's budget runs from the end of its backoff wait.
	t.Run("budget_after_wait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fs := newFailingSession()
			l := leaseOn(t, fs.sshSession, "db", time.Minute)
			l.dial(t.Context(), "tcp", "db:5432")
			fs.mu.Lock()
			fs.run = make(chan struct{})
			fs.mu.Unlock()
			start := time.Now()
			go l.dial(t.Context(), "tcp", "db:5432")
			time.Sleep(time.Second)
			synctest.Wait()
			fs.mu.Lock()
			defer fs.mu.Unlock()
			if d, _ := fs.ctx[1].Deadline(); d != start.Add(time.Second+time.Minute) {
				t.Errorf("login deadline %v after the dial, want the 1 s wait + the 1 min budget", d.Sub(start))
			}
			close(fs.run)
		})
	})
	// A login cancelled while it waits out its backoff leaves the backoff
	// as it was.
	t.Run("cancel_keeps_backoff", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fs := newFailingSession()
			l := leaseOn(t, fs.sshSession, "db", time.Minute)
			l.dial(t.Context(), "tcp", "db:5432")
			go l.dial(t.Context(), "tcp", "db:5432")
			synctest.Wait()
			l.release()
			synctest.Wait()
			fs.sshSession.mu.Lock()
			defer fs.sshSession.mu.Unlock()
			if fs.backoff != time.Second || len(fs.at) != 1 {
				t.Errorf("backoff %v after %d logins, want 1s after 1", fs.backoff, len(fs.at))
			}
		})
	})
	// A login waiting out its backoff never starts once the last lease is
	// released.
	t.Run("closed_no_login", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fs := newFailingSession()
			l := leaseOn(t, fs.sshSession, "db", connectTimeout)
			l.dial(t.Context(), "tcp", "db:5432")
			go l.dial(t.Context(), "tcp", "db:5432")
			synctest.Wait()
			l.release()
			time.Sleep(time.Minute)
			if n := len(fs.at); n != 1 {
				t.Errorf("%d logins, want none after the close", n)
			}
		})
	})
	t.Run("waiter_cancel", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fs := newFailingSession()
			fs.ok, fs.run = true, make(chan struct{})
			l := leaseOn(t, fs.sshSession, "db", 10*time.Minute)
			starter, stop := context.WithCancel(t.Context())
			waiter, cancel := context.WithCancel(t.Context())
			errs := make(chan error, 3)
			go func() { _, err := l.dial(starter, "tcp", "db:5432"); errs <- err }()
			synctest.Wait()
			go func() { _, err := l.dial(waiter, "tcp", "db:5432"); errs <- err }()
			var got error
			done := make(chan struct{})
			go func() {
				c, err := l.dial(t.Context(), "tcp", "db:5432")
				if err == nil {
					c.Close()
				}
				got = err
				close(done)
			}()
			synctest.Wait()
			stop()
			cancel()
			synctest.Wait()
			for range 2 {
				select {
				case err := <-errs:
					if !errors.Is(err, context.Canceled) {
						t.Errorf("a cancelled waiter returned %v", err)
					}
				default:
					t.Fatal("a cancelled waiter waited for the login")
				}
			}
			if fs.ctx[0].Err() != nil {
				t.Error("the login runs on the starter's context")
			}
			// A dial after the cancels still joins the one flight.
			late := make(chan error, 1)
			go func() {
				c, err := l.dial(t.Context(), "tcp", "db:5432")
				if err == nil {
					c.Close()
				}
				late <- err
			}()
			synctest.Wait()
			close(fs.run)
			<-done
			if err := <-late; err != nil {
				t.Errorf("a dial after the cancels: %v", err)
			}
			if got != nil || len(fs.at) != 1 {
				t.Errorf("the remaining waiter got %v after %d logins", got, len(fs.at))
			}
			fs.mu.Lock()
			fs.run = nil
			fs.mu.Unlock()
			fs.cur.retire()
			start := time.Now()
			if c, err := l.dial(t.Context(), "tcp", "db:5432"); err != nil || time.Since(start) != 0 {
				t.Errorf("the cancels moved the backoff: %v after %v", err, time.Since(start))
			} else {
				c.Close()
			}
			fs.replyClose()
		})
	})
}

func TestOwnerCloseFenceAndDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fail, ok := &sshtest.PGStub{Script: sshtest.PGFail}, &sshtest.PGStub{}
		o := &scriptOpener{open: func(n int) (ssh.Channel, <-chan *ssh.Request, error) {
			if n == 0 {
				return stubChannel(fail)
			}
			return stubChannel(ok)
		}}
		s := newGenSession(o)
		l := leaseOn(t, s.sshSession, "127.0.0.1", time.Minute)
		opts := fakeOptions(pgmo.SSLModeDisable)
		opts.Password = "\ufb01" // SASLprep folds it: pgmo retries a 28P01
		srv, err := connectOverTunnel(t.Context(), opts, l)
		if err != nil {
			t.Fatal(err)
		}
		l.mu.Lock()
		held := len(l.cleanups)
		l.mu.Unlock()
		if held == 0 {
			t.Fatal("the discarded pool's cleanup was not transferred to the owner")
		}
		block := make(chan struct{})
		l.addCleanup(block)
		start := time.Now()
		released := 0
		l.ownerClose(srv.Close, func() { released++ })
		if time.Since(start) != 0 || l.owner.Err() == nil {
			t.Error("the fence is not synchronous or left the owner context live")
		}
		if _, err := l.dial(t.Context(), "tcp", "127.0.0.1:5432"); !errors.Is(err, context.Canceled) {
			t.Errorf("a dial after the fence: %v", err)
		}
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if released != 0 || s.leases != 1 {
			t.Fatal("the lease was released before the owner's cleanups ended")
		}
		close(block)
		synctest.Wait()
		if released != 1 || s.leases != 0 {
			t.Errorf("released %d times, %d leases left, once the cleanups ended", released, s.leases)
		}
		time.Sleep(sshCleanupDeadline)
		synctest.Wait()
		if released != 1 {
			t.Errorf("released %d times", released)
		}
	})
}

// TestFailedConnectReleasesAfterCleanups: a connect failing after pgmo
// discarded two pools hands both to the lease's release.
func TestFailedConnectReleasesAfterCleanups(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fail := &sshtest.PGStub{Script: sshtest.PGFail}
		o := &scriptOpener{open: func(int) (ssh.Channel, <-chan *ssh.Request, error) { return stubChannel(fail) }}
		s := newGenSession(o)
		l := s.lease(config.RouteSnapshot{Route: config.Route{DBHost: "127.0.0.1", DBPort: "5432"}}, time.Minute)
		opts := fakeOptions(pgmo.SSLModeDisable)
		opts.Password = "\ufb01" // SASLprep folds it: pgmo retries a 28P01
		if _, err := connectOverTunnel(t.Context(), opts, l); err == nil {
			t.Fatal("connected")
		}
		synctest.Wait()
		l.mu.Lock()
		notified := len(l.cleanups)
		l.mu.Unlock()
		s.mu.Lock()
		defer s.mu.Unlock()
		if notified < 2 || s.leases != 0 {
			t.Errorf("%d cleanups notified, %d leases once they ended", notified, s.leases)
		}
	})
}

func TestOwnerCloseWithHeldCheckout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ok := &sshtest.PGStub{}
		o := &scriptOpener{open: func(int) (ssh.Channel, <-chan *ssh.Request, error) { return stubChannel(ok) }}
		s := newGenSession(o)
		l := leaseOn(t, s.sshSession, "127.0.0.1", time.Minute)
		sibling := leaseOn(t, s.sshSession, "127.0.0.1", time.Minute)
		srv, err := connectOverTunnel(t.Context(), fakeOptions(pgmo.SSLModeDisable), l)
		if err != nil {
			t.Fatal(err)
		}
		held, err := srv.Pool().Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		other, err := sibling.dial(t.Context(), "tcp", "127.0.0.1:5432")
		if err != nil {
			t.Fatal(err)
		}
		released := 0
		// The pools' Close waits for the checkout.
		l.ownerClose(srv.Close, func() { released++ })
		time.Sleep(sshCleanupDeadline - time.Millisecond)
		synctest.Wait()
		if released != 0 {
			t.Fatal("released before the owner's cleanup timeout")
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if released != 1 || s.leases != 1 || s.cur == nil || s.cur.set.isRetired() {
			t.Fatalf("released %d, %d leases: the held checkout kept the lease or took the session", released, s.leases)
		}
		if err := held.Conn().Ping(t.Context()); err == nil {
			t.Error("the held checkout's adapter survived the owner close")
		}
		if other.(*tunnelConn).cause != nil {
			t.Error("the sibling owner's adapter was aborted")
		}
		held.Release()
		other.Close()
		synctest.Wait()
		if released != 1 {
			t.Errorf("released %d times", released)
		}
	})
}

func TestOwnerCloseStalledIO(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &sshtest.FakeOpener{}
		s := newGenSession(o)
		l := leaseOn(t, s.sshSession, "db", time.Minute)
		c, err := l.dial(t.Context(), "tcp", "db:5432")
		if err != nil {
			t.Fatal(err)
		}
		read, got := make(chan error, 1), make(chan error, 1)
		go func() { _, err := c.Read(make([]byte, 1)); read <- err }()
		released := 0
		// The pools' Close waits for the stalled read.
		l.ownerClose(func() { got <- <-read }, func() { released++ })
		time.Sleep(sshCleanupDeadline - time.Millisecond)
		synctest.Wait()
		if released != 0 || len(got) != 0 {
			t.Fatal("the stalled read ended before the owner's cleanup timeout")
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if released != 1 || s.leases != 0 {
			t.Fatalf("stalled I/O held the lease: released %d, %d leases", released, s.leases)
		}
		if err := <-got; !errors.Is(err, context.Canceled) {
			t.Errorf("the stalled read ended with %v", err)
		}
		for _, ch := range o.Opened() {
			ch.ReplyClose()
		}
	})
}

// TestSSHLoginFlightSharing: one login serves every operation waiting on
// it, bounded by the budget alone; its failure is each one's own.
func TestSSHLoginFlightSharing(t *testing.T) {
	// The flight's deadline is the budget's, never its starter's.
	t.Run("starter_deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fs := newFailingSession()
			fs.ok, fs.run = true, make(chan struct{})
			l := leaseOn(t, fs.sshSession, "db", 10*time.Minute)
			start := time.Now()
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			errs := make(chan error, 1)
			go func() { _, err := l.dial(ctx, "tcp", "db:5432"); errs <- err }()
			synctest.Wait()
			if d, _ := fs.ctx[0].Deadline(); d != start.Add(10*time.Minute) {
				t.Errorf("login deadline %v, want the budget's %v", d.Sub(start), 10*time.Minute)
			}
			done := make(chan error, 1)
			go func() {
				c, err := l.dial(t.Context(), "tcp", "db:5432")
				if err == nil {
					c.Close()
				}
				done <- err
			}()
			if err := <-errs; !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("starter: %v", err)
			}
			time.Sleep(time.Minute)
			close(fs.run)
			if err := <-done; err != nil || len(fs.at) != 1 {
				t.Errorf("waiter after the starter's deadline: %v, %d logins", err, len(fs.at))
			}
			fs.mu.Lock()
			fs.run = nil
			fs.mu.Unlock()
			fs.replyClose()
		})
	})
	// A waiter on another operation's login commits that login's reason,
	// citing its session attempt.
	mismatch := &SSHError{Reason: ReasonHostKeyMismatch, keyHint: "hint", Phase: SSHPhaseHostKey, cause: errors.New("mismatch"),
		Fields: []SSHField{{"fingerprint", "SHA256:x"}}, Store: "pgms", StorePath: "known_hosts", StoreLine: 3, token: "[bastion]:22"}
	for _, as := range []*SSHError{nil, mismatch} {
		name := "waiter_adopts_unreachable"
		if as != nil {
			name = "waiter_adopts_mismatch"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fs := newFailingSession()
				fs.run, fs.as = make(chan struct{}), as
				l := leaseOn(t, fs.sshSession, "db", 10*time.Minute)
				r1, r2 := newAttemptRecorder("connect", func(string) {}), newAttemptRecorder("connect", func(string) {})
				e1, e2 := make(chan error, 1), make(chan error, 1)
				go func() { _, err := l.dial(withRecorder(t.Context(), r1), "tcp", "db:5432"); e1 <- err }()
				synctest.Wait()
				go func() { _, err := l.dial(withRecorder(t.Context(), r2), "tcp", "db:5432"); e2 <- err }()
				synctest.Wait()
				close(fs.run)
				own, _ := errors.AsType[*SSHError](<-e1)
				se := r2.commit(<-e2, time.Time{})
				if as != nil && own != nil && (own.Store != as.Store || own.StorePath != as.StorePath ||
					own.StoreLine != as.StoreLine || own.token != as.token || own.keyHint != as.keyHint) {
					t.Errorf("the login lost its refusal's store: %+v", own)
				}
				if own == nil || se == nil || se.Reason != own.Reason || se.Phase != own.Phase ||
					se.AttemptID != r2.op.id || se.SessionAttempt != own.AttemptID ||
					!slices.Equal(se.Fields, own.Fields) || se.Store != own.Store || se.StorePath != own.StorePath ||
					se.StoreLine != own.StoreLine || se.token != own.token || se.keyHint != own.keyHint {
					t.Errorf("waiter committed %+v, the login failed %+v", se, own)
				}
				// The waiter's report includes the session it cites.
				if se != nil && own != nil && (!slices.Contains(se.Report(), "env: attempt="+se.AttemptID+" parent=- session="+own.AttemptID) ||
					!slices.ContainsFunc(se.Report(), func(s string) bool {
						return strings.HasPrefix(s, "ssh: attempt="+own.AttemptID+" phase=start ")
					})) {
					t.Errorf("waiter report lacks session %s: %q", own.AttemptID, se.Report())
				}
			})
		})
	}
	// A terminal login failure is the operation's answer to its later
	// dials, a fallback's included: the credentials are submitted once.
	for _, as := range []*SSHError{{Reason: ReasonAuthFailed, Phase: SSHPhaseAuth}, mismatch,
		{Reason: ReasonTrustStore, Phase: SSHPhaseHostKey, Store: "user", StorePath: "known_hosts"}} {
		t.Run("terminal_once_"+as.Reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fs := newFailingSession()
				fs.as = as
				l := leaseOn(t, fs.sshSession, "db", 10*time.Minute)
				ctx := withRecorder(t.Context(), newAttemptRecorder("connect", func(string) {}))
				_, first := l.dial(ctx, "tcp", "db:5432")
				start := time.Now()
				_, again := l.dial(ctx, "tcp", "db:5432")
				if len(fs.at) != 1 || time.Since(start) != 0 || again != first {
					t.Errorf("%s: %d logins, the second dial after %v: %v, %v", as.Reason, len(fs.at), time.Since(start), first, again)
				}
			})
		})
	}
	// A login ending after every owner released the session retires its
	// generation: no orphan session.
	t.Run("orphan_retired", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fs := newFailingSession()
			fs.ok, fs.run = true, make(chan struct{})
			l := fs.lease(config.RouteSnapshot{Route: config.Route{DBHost: "db", DBPort: "5432"}}, time.Minute)
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { l.dial(ctx, "tcp", "db:5432"); close(done) }()
			synctest.Wait()
			cancel()
			<-done
			l.release()
			close(fs.run)
			synctest.Wait()
			fs.mu.Lock()
			defer fs.mu.Unlock()
			if fs.cur == nil || !fs.cur.set.isRetired() {
				t.Error("the login after the last release left a live generation")
			}
		})
	})
	// A generation retired while a channel opens on it is redialled once.
	t.Run("retired_during_open", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var s *genSession
			o2 := &sshtest.FakeOpener{}
			o1 := &scriptOpener{open: func(int) (ssh.Channel, <-chan *ssh.Request, error) {
				s.cur.retire()
				return stubChannel(&sshtest.PGStub{})
			}}
			s = newGenSession(o1, o2)
			l := leaseOn(t, s.sshSession, "db", time.Minute)
			c, err := l.dial(t.Context(), "tcp", "db:5432")
			if err != nil || s.connects != 2 {
				t.Fatalf("dial: %v after %d logins", err, s.connects)
			}
			c.Close()
			synctest.Wait()
			for _, ch := range o2.Opened() {
				ch.ReplyClose()
			}
		})
	})
}

// A channel open failing on a lost transport retires the generation and
// traces that cause (P1): the transport watcher then finds it retired.
func TestOpenTransportLossRetireTraced(t *testing.T) {
	var s traceLines
	g := newSSHGen(&sshtest.FakeOpener{Err: io.EOF})
	g.attempt = newAttemptRecorder("connect", s.sink).start("connect", nil)
	if _, err := g.set.open(t.Context(), "db:5432", nil); !errors.As(err, new(*TunnelRetiredError)) {
		t.Fatalf("open over a lost transport: %v", err)
	}
	if text := strings.Join(s.lines, "\n"); !strings.Contains(text, "event=retire cause=transport gen="+strconv.FormatUint(g.id, 10)) {
		t.Errorf("trace:\n%s", text)
	}
}

// lostTransport fails every keep-alive send: the transport is gone.
type lostTransport struct{}

func (lostTransport) SendRequest(string, bool, []byte) (bool, []byte, error) {
	return false, nil, io.EOF
}

// A keep-alive in flight when the transport is lost retires the generation
// as the transport's loss, never a miss (P2).
func TestKeepAliveTransportLossNotAMiss(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s traceLines
		g := newSSHGen(&sshtest.FakeOpener{})
		g.attempt = newAttemptRecorder("connect", s.sink).start("connect", nil)
		g.keepAlive(lostTransport{})
		text := strings.Join(s.lines, "\n")
		if !g.set.isRetired() || strings.Contains(text, "keepalive-miss") || strings.Contains(text, "cause=keepalive") ||
			!strings.Contains(text, "event=retire cause=transport gen="+strconv.FormatUint(g.id, 10)) {
			t.Fatalf("retired %v, trace:\n%s", g.set.isRetired(), text)
		}
	})
}

// Only the call that retires traces: a second retire, whatever its cause,
// returns false and adds no line.
func TestRetireForTracesOnce(t *testing.T) {
	cs := newChannelSet(nil, 1, nil)
	var traced []string
	cs.traceRetire = func(cause string) { traced = append(traced, cause) }
	if !cs.retireFor("transport") || cs.retireFor("keepalive") {
		t.Fatal("want only the first retireFor to retire")
	}
	if !slices.Equal(traced, []string{"transport"}) {
		t.Fatalf("traced %q", traced)
	}
}

// hangingTunnel is a server connected through generation 1, whose
// channels hang on hang(), and generation 2's, which answer.
type hangingTunnel struct {
	s   *genSession
	l   *sshLease
	srv *pgmo.Server

	mu    sync.Mutex
	conns []*hangConn
}

func newHangingTunnel(t *testing.T) *hangingTunnel {
	clearLibpqEnv(t)
	stub := &sshtest.PGStub{}
	h := &hangingTunnel{}
	gen1 := &scriptOpener{open: func(int) (ssh.Channel, <-chan *ssh.Request, error) {
		ch, reqs, c := hangChannel(stub)
		h.mu.Lock()
		h.conns = append(h.conns, c)
		h.mu.Unlock()
		return ch, reqs, nil
	}}
	gen2 := &scriptOpener{open: func(int) (ssh.Channel, <-chan *ssh.Request, error) { return stubChannel(stub) }}
	h.s = newGenSession(gen1, gen2)
	h.l = leaseOn(t, h.s.sshSession, "127.0.0.1", time.Minute)
	srv, err := connectOverTunnel(t.Context(), fakeOptions(pgmo.SSLModeDisable), h.l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	h.srv = srv
	return h
}

// stall hangs generation 1, runs f, and when f's statement is in flight
// calls interrupt; it returns f's error.
func (h *hangingTunnel) stall(t *testing.T, f func(context.Context) error, interrupt func()) error {
	h.mu.Lock()
	for _, c := range h.conns {
		c.hang.Store(true)
	}
	h.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f(ctx) }()
	waitFor(t, func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, c := range h.conns {
			if c.swallowed.Load() {
				return true
			}
		}
		return false
	})
	interrupt()
	return <-done
}

func (h *hangingTunnel) connects() int {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	return h.s.connects
}

func (h *hangingTunnel) retire() {
	h.s.mu.Lock()
	g := h.s.cur
	h.s.mu.Unlock()
	g.retire()
}

func TestRetiredGenerationReadRetries(t *testing.T) {
	t.Run("read", func(t *testing.T) {
		h := newHangingTunnel(t)
		err := h.stall(t, func(ctx context.Context) error {
			_, err := pgmo.NewServer(ctx, h.srv.Pool())
			return err
		}, h.retire)
		if err != nil || h.connects() != 2 {
			t.Fatalf("a read on a retired generation: %v, %d connects", err, h.connects())
		}
	})
	t.Run("exec", func(t *testing.T) {
		h := newHangingTunnel(t)
		c, err := h.srv.Pool().Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		err = h.stall(t, func(ctx context.Context) error {
			_, err := c.Exec(ctx, "SELECT 1")
			return err
		}, h.retire)
		// pgx's simple protocol reports its second receive (conn closed):
		// the adapter's own error is read back from it.
		_, first := c.Conn().PgConn().Conn().Read(make([]byte, 1))
		if err == nil || !errors.As(first, new(*TunnelRetiredError)) || h.connects() != 1 {
			t.Fatalf("an exec on a retired generation: %v (adapter %v), %d connects", err, first, h.connects())
		}
	})
	t.Run("tx", func(t *testing.T) {
		h := newHangingTunnel(t)
		tx, err := h.srv.Pool().Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		err = h.stall(t, func(ctx context.Context) error {
			var v int
			return tx.QueryRow(ctx, "SELECT 1").Scan(&v, new(string))
		}, h.retire)
		if !errors.As(err, new(*TunnelRetiredError)) || h.connects() != 1 {
			t.Fatalf("a read in a transaction on a retired generation: %v, %d connects", err, h.connects())
		}
	})
	t.Run("owner", func(t *testing.T) {
		h := newHangingTunnel(t)
		err := h.stall(t, func(ctx context.Context) error {
			_, err := pgmo.NewServer(ctx, h.srv.Pool())
			return err
		}, h.l.release)
		if !errors.Is(err, errOwnerClosed) || h.connects() != 1 {
			t.Fatalf("a read when its owner closed: %v, %d connects", err, h.connects())
		}
	})
}

func TestDirectConnectionLogsNothingNew(t *testing.T) {
	clearLibpqEnv(t)
	stub := &sshtest.PGStub{}
	addr, err := stub.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer stub.Close()
	tr := captureTrace(t)
	var buf bytes.Buffer
	out, flags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	defer func() { log.SetOutput(out); log.SetFlags(flags) }()
	host, port := splitAddr(t, addr)
	sc, err := Connect(t.Context(), config.Connection{Name: "direct", AuthMethod: config.AuthPassword,
		Host: host, Port: port, Database: "postgres", User: "pg", Password: "pw", SSLMode: "disable"}, RoleQuery)
	if err != nil {
		t.Fatal(err)
	}
	sc.Close()
	if lines := tr.all(); len(lines) != 0 || strings.Contains(buf.String(), "ssh") {
		t.Errorf("a direct connection traced %v, logged %q", lines, buf.String())
	}
}

func TestSSHSecretCanary(t *testing.T) {
	const canary = "CANARY-pg-secret-7f3a"
	f := newTunnelFixture(t)
	f.stub.Script = sshtest.PGFail
	f.conn.Password = canary
	tr := captureTrace(t)
	_, err := Connect(t.Context(), f.conn, RoleQuery)
	if err == nil {
		t.Fatal("a refused login connected")
	}
	text := []string{err.Error()}
	if se, ok := errors.AsType[*SSHError](err); ok {
		text = append(text, se.Report()...)
	}
	text = append(text, tr.all()...)
	for _, s := range text {
		if strings.Contains(s, canary) || strings.Contains(s, f.conn.SSH.KeyFile) {
			t.Errorf("a secret or the key path leaked: %q", s)
		}
	}
}

// genSession is a session whose nth generation opens channels on
// openers[n]; connects counts them.
type genSession struct {
	*sshSession
	connects int
}

func newGenSession(openers ...channelOpener) *genSession {
	gs := &genSession{}
	gs.sshSession = &sshSession{connect: func(context.Context, *AttemptRecorder, time.Time) (*sshGen, error) {
		gs.connects++
		return newSSHGen(openers[gs.connects-1]), nil
	}}
	return gs
}

// leaseOn is a lease on s routed to host:5432, released at t's end.
func leaseOn(t *testing.T, s *sshSession, host string, budget time.Duration) *sshLease {
	l := s.lease(config.RouteSnapshot{Route: config.Route{DBHost: host, DBPort: "5432"}}, budget)
	t.Cleanup(l.release)
	return l
}

func TestLeaseReleasedExactlyOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &sshtest.FakeOpener{}
		s := newGenSession(o)
		forgot := 0
		s.forget = func(*sshSession) { forgot++ }
		a, b := leaseOn(t, s.sshSession, "db", time.Minute), leaseOn(t, s.sshSession, "db", time.Minute)
		if _, err := a.dial(t.Context(), "tcp", "db:5432"); err != nil {
			t.Fatal(err)
		}
		g := s.cur
		a.release()
		a.release()
		if s.leases != 1 || g.set.isRetired() || forgot != 0 {
			t.Fatalf("after one owner's double release: leases %d, retired %v, forgotten %d", s.leases, g.set.isRetired(), forgot)
		}
		b.release()
		b.release()
		if s.leases != 0 || !g.set.isRetired() || s.cur != nil || forgot != 1 {
			t.Fatalf("after the last release: leases %d, retired %v, forgotten %d", s.leases, g.set.isRetired(), forgot)
		}
		o.Opened()[0].ReplyClose()
	})
}

// TestReleaseRacingAcquire: an acquire racing the last release gets a new
// session, never the closing one.
func TestReleaseRacingAcquire(t *testing.T) {
	m := &tunnelManager{sessions: map[sshSessionKey]*sshSession{}}
	snap := config.RouteSnapshot{ID: "rec", Route: config.Route{SSHToken: "bastion", DBHost: "db", DBPort: "5432"}}
	set := &config.SSHSettings{}
	l := m.acquire(snap, set, nil, time.Minute)
	s := l.s
	var late *sshLease
	forget := s.forget
	s.forget = func(x *sshSession) {
		late = m.acquire(snap, set, nil, time.Minute)
		forget(x)
	}
	l.release()
	if late == nil || late.s == s || m.sessions[sessionKeyOf(snap)] != late.s {
		t.Fatalf("an acquire during the last release leased the closing session")
	}
	late.release()
}

// stallCloseChannel is a channel whose Close waits for gate: a peer that
// never answers.
type stallCloseChannel struct {
	ssh.Channel
	gate chan struct{}
}

func (c *stallCloseChannel) Close() error {
	<-c.gate
	return c.Channel.Close()
}

// TestReleaseStalledCloseOffLock: an owner's release whose channel close
// stalls neither blocks nor holds up a sibling's dial.
func TestReleaseStalledCloseOffLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		o := &scriptOpener{open: func(int) (ssh.Channel, <-chan *ssh.Request, error) {
			a, _ := net.Pipe()
			c := &pipeChannel{Conn: a, reqs: make(chan *ssh.Request)}
			return &stallCloseChannel{c, gate}, c.reqs, nil
		}}
		s := newGenSession(o)
		a, b := leaseOn(t, s.sshSession, "db", time.Minute), leaseOn(t, s.sshSession, "db", time.Minute)
		if _, err := a.dial(t.Context(), "tcp", "db:5432"); err != nil {
			t.Fatal(err)
		}
		released, dialed := make(chan struct{}), make(chan error, 1)
		go func() { a.release(); close(released) }()
		select {
		case <-released:
		case <-time.After(time.Second):
			t.Error("release blocked on a stalled channel close")
		}
		go func() {
			_, err := b.dial(t.Context(), "tcp", "db:5432")
			dialed <- err
		}()
		select {
		case err := <-dialed:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(time.Second):
			t.Error("a sibling's dial blocked behind a stalled close")
		}
		close(gate)
		b.release()
		synctest.Wait()
	})
}

func TestOwnerCloseLeavesSiblingOwner(t *testing.T) {
	t.Run("leases", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			o := &sshtest.FakeOpener{}
			s := newGenSession(o)
			a, b := leaseOn(t, s.sshSession, "db", time.Minute), leaseOn(t, s.sshSession, "db", time.Minute)
			ca, err := a.dial(t.Context(), "tcp", "db:5432")
			if err != nil {
				t.Fatal(err)
			}
			cb, err := b.dial(t.Context(), "tcp", "db:5432")
			if err != nil {
				t.Fatal(err)
			}
			a.release()
			if _, err := ca.Read(make([]byte, 1)); !errors.Is(err, context.Canceled) {
				t.Fatalf("the closed owner's read: %v", err)
			}
			o.Opened()[1].Feed([]byte("ok"))
			buf := make([]byte, 2)
			if _, err := cb.Read(buf); err != nil || string(buf) != "ok" || s.cur.set.isRetired() {
				t.Fatalf("the sibling's read: %q %v", buf, err)
			}
			cb.Close()
			synctest.Wait()
			for _, ch := range o.Opened() {
				ch.ReplyClose()
			}
		})
	})
	t.Run("connect", func(t *testing.T) {
		f := newTunnelFixture(t)
		a, err := Connect(t.Context(), f.conn, RoleExplorer)
		if err != nil {
			t.Fatal(err)
		}
		b, err := Connect(t.Context(), f.conn, RoleQuery)
		if err != nil {
			t.Fatal(err)
		}
		defer b.Close()
		a.Close()
		a.Close()
		var v int
		if err := b.Server.Pool().QueryRow(t.Context(), "SELECT 1").Scan(&v, new(string)); err != nil {
			t.Fatalf("the sibling owner after the other's close: %v", err)
		}
		if n := f.srv.Counts().Verified; n != 1 {
			t.Errorf("%d SSH logins, want 1", n)
		}
	})
}

func TestCancelUsesOriginatingGeneration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o1, o2 := &sshtest.FakeOpener{}, &sshtest.FakeOpener{}
		s := newGenSession(o1, o2)
		l := leaseOn(t, s.sshSession, "db", time.Minute)
		c1, err := l.dial(t.Context(), "tcp", "db:5432")
		if err != nil {
			t.Fatal(err)
		}
		a1 := c1.RemoteAddr()
		if a1.Network() != "pgms-ssh" || a1.String() != strconv.FormatUint(s.cur.id, 10)+"/db:5432" {
			t.Fatalf("RemoteAddr %s %s", a1.Network(), a1)
		}
		s.cur.retire()
		c2, err := l.dial(t.Context(), "tcp", "db:5432")
		if err != nil {
			t.Fatal(err)
		}
		tr := captureTrace(t)
		if _, err := l.dial(t.Context(), a1.Network(), a1.String()); !errors.As(err, new(*TunnelRetiredError)) {
			t.Fatalf("cancel on a retired generation: %v", err)
		}
		// Its operation still ends with a terminal line.
		if lines := tr.all(); len(lines) != 2 || !strings.Contains(lines[1], " phase=channel result=fail ") {
			t.Errorf("cancel on a retired generation traced %q", lines)
		}
		if n := len(o2.Opened()); n != 1 {
			t.Fatalf("the cancel of generation 1 opened on generation 2: %d opens", n)
		}
		if _, err := l.dial(t.Context(), c2.RemoteAddr().Network(), c2.RemoteAddr().String()); err != nil || len(o2.Opened()) != 2 {
			t.Fatalf("cancel on the live generation: %v, %d opens", err, len(o2.Opened()))
		}
		l.release()
		for _, ch := range append(o1.Opened(), o2.Opened()...) {
			ch.ReplyClose()
		}
	})
}

func TestSSHCancelWireRouting(t *testing.T) {
	f := newTunnelFixture(t)
	sc, err := Connect(t.Context(), f.conn, RoleQuery)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()
	c, err := sc.Server.Pool().Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	before := f.srv.Counts()
	if err := c.Conn().PgConn().CancelRequest(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.srv.Counts(); got.Cancels != before.Cancels+1 || got.Opens != before.Opens+1 {
		t.Errorf("cancel: %+v, before %+v", got, before)
	}
	gen, _, _ := strings.Cut(c.Conn().PgConn().Conn().RemoteAddr().String(), "/")
	_, err = sc.ssh.dial(t.Context(), "pgms-ssh", gen+"/127.0.0.1:1")
	wantReason(t, err, ReasonRouteNotAuthorized, SSHPhaseChannel)
	for _, r := range f.srv.Requests() {
		if r.Kind == "channel" && r.Dest != f.dbAddr() {
			t.Errorf("request %+v", r)
		}
	}
	if n := f.direct.Accepts(); n != 0 {
		t.Errorf("%d direct dials", n)
	}
}

func TestSSHCancelOverTLS(t *testing.T) {
	f := newTunnelFixture(t)
	tc, ca, err := sshtest.SelfSignedTLS()
	if err != nil {
		t.Fatal(err)
	}
	f.stub.TLS = tc
	root := filepath.Join(t.TempDir(), "root.crt")
	if err := os.WriteFile(root, ca, 0o600); err != nil {
		t.Fatal(err)
	}
	f.conn.SSLMode, f.conn.SSLRootCert = pgmo.SSLModeVerifyFull, root
	sc, err := Connect(t.Context(), f.conn, RoleQuery)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()
	c, err := sc.Server.Pool().Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	tls := f.stub.TLSSessions()
	if err := c.Conn().PgConn().CancelRequest(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := f.stub.TLSSessions(); n != tls+1 {
		t.Errorf("TLS sessions %d after the cancel, want %d", n, tls+1)
	}
	if n := f.srv.Counts().Cancels; n != 0 {
		t.Errorf("%d plaintext CancelRequests crossed the bastion", n)
	}
	var v int
	if err := c.QueryRow(t.Context(), "SELECT 1").Scan(&v, new(string)); err != nil {
		t.Errorf("the session after the cancel: %v", err)
	}
}

func TestCancelNoReplyFallsBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stub := &sshtest.PGStub{}
		var hc *hangConn
		cancels := &sshtest.FakeOpener{}
		o := &scriptOpener{open: func(n int) (ssh.Channel, <-chan *ssh.Request, error) {
			if n == 0 {
				var ch ssh.Channel
				var reqs <-chan *ssh.Request
				ch, reqs, hc = hangChannel(stub)
				return ch, reqs, nil
			}
			return cancels.OpenChannel("direct-tcpip", nil)
		}}
		s := newGenSession(o)
		l := leaseOn(t, s.sshSession, "127.0.0.1", time.Minute)
		srv, err := connectOverTunnel(t.Context(), fakeOptions(pgmo.SSLModeDisable), l)
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Close()
		c, err := srv.Pool().Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		hc.hang.Store(true)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		start := time.Now()
		_, err = c.Exec(ctx, "SELECT pg_sleep(60)")
		if d := time.Since(start); err == nil || d > time.Second+cancelFallbackBound {
			t.Fatalf("no-reply cancel: %v after %v", err, d)
		}
		if !c.Conn().IsClosed() {
			t.Error("the session survived a cancel with no reply")
		}
		c.Release()
		if s.connects != 1 || len(cancels.Opened()) != 1 {
			t.Errorf("%d connects, %d cancel channels", s.connects, len(cancels.Opened()))
		}
		srv.Close()
		l.release()
		time.Sleep(2 * sshCleanupDeadline)
		for _, ch := range cancels.Opened() {
			ch.ReplyClose()
		}
	})
}

// cancelFallbackBound is pgmo's cancelFallback (5 s) and pgx's settle.
const cancelFallbackBound = 6 * time.Second

// hangConn is a channel to stub whose writes are swallowed once hang is
// set: a server that never answers. swallowed reports a request sent.
type hangConn struct {
	*pipeChannel
	hang, swallowed atomic.Bool
}

func (c *hangConn) Write(b []byte) (int, error) {
	if c.hang.Load() {
		c.swallowed.Store(true)
		return len(b), nil
	}
	return c.pipeChannel.Write(b)
}

func hangChannel(stub *sshtest.PGStub) (ssh.Channel, <-chan *ssh.Request, *hangConn) {
	ch, reqs, _ := stubChannel(stub)
	c := &hangConn{pipeChannel: ch.(*pipeChannel)}
	return c, reqs, c
}
