package db

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/db/sshtest"
	"golang.org/x/crypto/ssh"
)

// sshCanary is planted in every cause and non-allowlisted field; no
// rendering may show it.
const sshCanary = "c4n4ry-s3cret"

func TestSSHErrorsSanitized(t *testing.T) {
	t.Run("raw", func(t *testing.T) {
		typed := newSSHError(ReasonAuthFailed, SSHPhaseAuth, context.DeadlineExceeded)
		budget := fmt.Errorf("open: %w", errSSHBudget)
		for _, c := range []struct {
			name  string
			err   error
			phase SSHPhase
			want  string
		}{
			{"typed_wins", fmt.Errorf("pgx: %w", typed), SSHPhaseChannel, ReasonAuthFailed},
			{"deadline_tcp", context.DeadlineExceeded, SSHPhaseTCP, ReasonTimeout},
			{"deadline_handshake", context.DeadlineExceeded, SSHPhaseHandshake, ReasonTimeout},
			{"deadline_auth", context.DeadlineExceeded, SSHPhaseAuth, ReasonTimeout},
			{"deadline_channel", context.DeadlineExceeded, SSHPhaseChannel, ReasonTimeout},
			{"deadline_wait", context.DeadlineExceeded, SSHPhaseWait, ReasonTimeout},
			{"deadline_pg", fmt.Errorf("connect: %w", context.DeadlineExceeded), SSHPhasePG, ReasonPGOther},
			{"budget_channel", budget, SSHPhaseChannel, ReasonTimeout},
			{"budget_pg", budget, SSHPhasePG, ReasonPGOther},
			{"canceled", fmt.Errorf("x: %w", context.Canceled), SSHPhaseChannel, ReasonCanceled},
			{"other", errors.New("boom"), SSHPhaseTCP, ""},
		} {
			if got := classifySSH(c.err, c.phase); got != c.want {
				t.Errorf("%s: classifySSH = %q, want %q", c.name, got, c.want)
			}
		}

		cause := fmt.Errorf("ssh: handshake failed: banner %s, key /home/u/.ssh/%s, password %s", sshCanary, sshCanary, sshCanary)
		for reason := range sshMessages {
			e := newSSHError(reason, SSHPhaseChannel, cause)
			e.AttemptID, e.ParentAttempt = "0a1b2c3d", "4e5f6a7b"
			e.Fields = []SSHField{
				{"route", "bastion:22"}, {"ssh_user", "u"}, {"db", "db:5432"},
				{"sqlstate", sshCanary}, {"key_file", "/home/u/.ssh/" + sshCanary},
				{"reject_msg", sshCanary},
			}
			for _, err := range []error{e, e.publish(nil)} {
				msg := err.Error()
				if strings.Contains(msg, sshCanary) || strings.Contains(msg, "ssh: handshake") || strings.ContainsAny(msg, "\r\n") {
					t.Errorf("%s: Error() leaks: %q", reason, msg)
				}
				if errors.Unwrap(err) != nil {
					t.Errorf("%s: SSHError unwraps", reason)
				}
				if SSHCause(fmt.Errorf("w: %w", err)) != cause {
					t.Errorf("%s: SSHCause lost the cause", reason)
				}
			}
			if msg := e.publish(nil).Error(); !strings.Contains(msg, "0a1b2c3d") || !strings.Contains(msg, "bastion:22") || !strings.Contains(msg, "db:5432") {
				t.Errorf("%s: final Error() lacks the attempt id or allowlisted fields: %q", reason, msg)
			}
		}
		e := newSSHError(ReasonPGAuth, SSHPhasePG, nil)
		e.Fields = []SSHField{{"sqlstate", "28P01"}}
		if msg := e.publish(nil).Error(); !strings.Contains(msg, "28P01") {
			t.Errorf("valid SQLSTATE dropped: %q", msg)
		}

		deadline := newSSHError(ReasonTimeout, SSHPhaseChannel, fmt.Errorf("open: %w", errSSHBudget))
		cancel := newSSHError(ReasonCanceled, SSHPhaseChannel, context.Canceled)
		for _, err := range []error{deadline, cancel, fmt.Errorf("pgx: %w", deadline)} {
			var ne net.Error
			if errors.As(err, &ne) {
				t.Errorf("%v is a net.Error", err)
			}
		}
		if !errors.Is(deadline, context.DeadlineExceeded) || errors.Is(deadline, context.Canceled) {
			t.Error("budget error: Is(DeadlineExceeded) must hold, Is(Canceled) not")
		}
		if !errors.Is(fmt.Errorf("w: %w", cancel), context.Canceled) || errors.Is(cancel, context.DeadlineExceeded) {
			t.Error("cancel error: Is(Canceled) must hold, Is(DeadlineExceeded) not")
		}
		if errors.Is(newSSHError(ReasonAuthFailed, SSHPhaseAuth, errors.New("x")), context.DeadlineExceeded) {
			t.Error("auth failure matches DeadlineExceeded")
		}
		if err := errors.New("plain"); SSHCause(err) != err {
			t.Error("SSHCause of a chain without *SSHError is not the error itself")
		}
	})
	t.Run("rendering", func(t *testing.T) {
		cause := fmt.Errorf("ssh: handshake failed: banner %s, key /home/u/.ssh/%s", sshCanary, sshCanary)
		for reason := range sshMessages {
			e := newSSHError(reason, SSHPhaseChannel, cause)
			e.AttemptID = "0a1b2c3d"
			e.Fields = []SSHField{{"route", "bastion:22"}, {"sqlstate", sshCanary}, {"key_file", "/home/u/.ssh/" + sshCanary}}
			for _, se := range []*SSHError{e, e.publish(nil)} {
				outer := fmt.Errorf("pgmo: open session on %q: %s: %w", sshCanary, sshCanary, se)
				if got := ErrText(RouteSSH, outer); got != se.Error() {
					t.Errorf("%s: ErrText = %q, want %q", reason, got, se.Error())
				}
				for _, verb := range []string{"%v", "%+v", "%s", "%q"} {
					if got := fmt.Sprintf(verb, Rendered(RouteSSH, outer)); strings.Contains(got, sshCanary) || strings.Contains(got, "ssh: handshake") {
						t.Errorf("%s, %s: Rendered leaks: %q", reason, verb, got)
					}
				}
				if got := ErrText(RouteDirect, outer); got != outer.Error() {
					t.Errorf("%s: direct ErrText = %q, want err.Error()", reason, got)
				}
			}
		}
	})
}

// TestSSHErrorClassifierInChain: the shipped chain renders an *SSHError
// reached through an outer chain that also holds a pgmo sentinel as the
// SSHError's own text, not the sentinel's.
func TestSSHErrorClassifierInChain(t *testing.T) {
	e := newSSHError(ReasonForwardingRefused, SSHPhaseChannel, errors.New(sshCanary))
	e.AttemptID = "0a1b2c3d"
	sshErr := e.publish(nil)
	outer := fmt.Errorf("open: %w; %w", sshErr, pgmo.ErrNotFound)
	if se, ok := errors.AsType[*SSHError](outer); !ok || se != sshErr {
		t.Fatal("precondition: errors.As does not reach the *SSHError")
	}
	if !errors.Is(outer, pgmo.ErrNotFound) {
		t.Fatal("precondition: errors.Is does not reach the pgmo sentinel")
	}
	if errors.Unwrap(sshErr) != nil {
		t.Fatal("precondition: SSHError unwraps")
	}
	if got := ErrText(RouteSSH, outer); got != sshErr.Error() {
		t.Errorf("ErrText = %q, want %q", got, sshErr.Error())
	}
	if got := ErrText(RouteDirect, outer); got != outer.Error() {
		t.Errorf("direct: %q, want err.Error()", got)
	}
	lost := fmt.Errorf("read: %w", &TunnelRetiredError{Gen: 3})
	if got := ErrText(RouteSSH, lost); got != sshTunnelLostText {
		t.Errorf("tunnel loss: %q, want %q", got, sshTunnelLostText)
	}
}

// TestSSHErrorRenderingBoundary: internal/db's renderers — the SSHError's
// text, ErrText, the trace and the frozen report — never emit an opaque
// cause's text, here a disconnect message.
func TestSSHErrorRenderingBoundary(t *testing.T) {
	t.Run("renderer", func(t *testing.T) {
		var lines []string
		r := newAttemptRecorder("connect", func(l string) { lines = append(lines, l) }, SSHField{"route", "bastion:22"})
		a := r.start("connect", nil)
		p := a.fail(ReasonHandshakeFailed, SSHPhaseHandshake, errors.New("ssh: disconnect, reason 2: "+sshCanary))
		outer := fmt.Errorf("failed to connect to `host=db`: %w", p)
		if got := ErrText(RouteSSH, outer); got != sshProvisionalText {
			t.Errorf("provisional: ErrText = %q, want the fixed text", got)
		}
		final := r.commit(outer, time.Time{})
		if final == nil || !final.Final() || final.Report() == nil {
			t.Fatalf("commit: %#v", final)
		}
		wrapped := fmt.Errorf("pgmo: open session on %q: %w", "app", final)
		texts := append(append(slices.Clone(lines), final.Report()...), final.Error(),
			ErrText(RouteSSH, wrapped),
			fmt.Sprintf("%+v", Rendered(RouteSSH, wrapped)))
		for _, s := range texts {
			if strings.Contains(s, sshCanary) || strings.Contains(s, "disconnect") {
				t.Errorf("leaks the cause: %q", s)
			}
		}
		if got := ErrText(RouteSSH, wrapped); got != final.Error() || !strings.Contains(got, final.AttemptID) {
			t.Errorf("ErrText = %q, want the final error's text %q", got, final.Error())
		}
	})
}

// TestSSHSessionStartSettles: SSHSessionStart settles a dedicated session
// start on an SSH route as a final *SSHError with its report — a
// PostgreSQL startup failure on its channel attempt, reduced to its
// SQLSTATE — and leaves a direct route's and a statement's error as is.
func TestSSHSessionStartSettles(t *testing.T) {
	failing := func(int) (ssh.Channel, <-chan *ssh.Request, error) {
		return stubChannel(&sshtest.PGStub{Script: sshtest.PGFail})
	}
	// start opens a session on l at sslmode, wrapped as pgmo's OpenSession.
	start := func(t *testing.T, ctx context.Context, l *sshLease, sslmode string) error {
		t.Helper()
		err := pgxConnect(ctx, "host=127.0.0.1 user=u dbname=app sslmode="+sslmode, time.Minute, l.dial)
		if err == nil {
			t.Fatal("precondition: the startup succeeded")
		}
		return fmt.Errorf("pgmo: open session on %q: %w", "app", err)
	}
	// final is got, a settled error: the published *SSHError itself.
	final := func(t *testing.T, got error, reason string) *SSHError {
		t.Helper()
		se, ok := got.(*SSHError)
		if !ok || !se.Final() {
			t.Fatalf("settled to %T %v, want a final *SSHError", got, got)
		}
		if se.Reason != reason || se.Phase != SSHPhasePG {
			t.Fatalf("settled as %s/%s, want %s/pg", se.Reason, se.Phase, reason)
		}
		if ErrText(RouteSSH, got) != se.Error() {
			t.Errorf("ErrText = %q, want %q", ErrText(RouteSSH, got), se.Error())
		}
		return se
	}
	// started is a session start on l at sslmode through SSHSessionStart,
	// settled pause after it returned.
	started := func(t *testing.T, ctx context.Context, l *sshLease, sslmode, reason string, pause time.Duration) *SSHError {
		t.Helper()
		ctx, settle := (&ServerConn{ssh: l}).SSHSessionStart(ctx)
		err := start(t, ctx, l, sslmode)
		time.Sleep(pause)
		return final(t, settle(err), reason)
	}
	// stalled starts a session on o at sslmode=prefer through
	// SSHSessionStart, the startup stub never answering, and cancels it or
	// lets it time out: the settled error and the channels.
	stalled := func(t *testing.T, o channelOpener, stub *sshtest.PGStub, reason string) (*SSHError, *traceLog, []string) {
		t.Helper()
		t.Cleanup(stub.Close)
		l, _ := fakeLease(t, o, "127.0.0.1:5432")
		tr := captureTrace(t)
		t.Cleanup(func() {
			if t.Failed() {
				t.Log(strings.Join(tr.all(), "\n"))
			}
		})
		var ctx context.Context
		var cancel context.CancelFunc
		if reason == ReasonCanceled {
			ctx, cancel = context.WithCancel(t.Context())
		} else {
			ctx, cancel = context.WithTimeout(t.Context(), 300*time.Millisecond)
		}
		defer cancel()
		go func() {
			for len(stub.Startups()) == 0 && ctx.Err() == nil {
				time.Sleep(5 * time.Millisecond)
			}
			if reason == ReasonCanceled {
				cancel()
			}
		}()
		// The pause puts the settle past the clock's resolution after the
		// cancel: only the recorded end of the operation bounds D then.
		se := started(t, ctx, l, "prefer", reason, 50*time.Millisecond)
		return se, tr, tr.attempts("channel")
	}
	t.Run("core", func(t *testing.T) {
		l, _ := fakeLease(t, &scriptOpener{open: failing}, "127.0.0.1:5432")
		tr := captureTrace(t)
		stmt := fmt.Errorf("vacuum: %w", &pgconn.PgError{Code: "42501", Message: sshCanary})
		se := started(t, t.Context(), l, "disable", ReasonPGAuth, 0)
		ids := tr.attempts("channel")
		if len(ids) != 1 || se.AttemptID != ids[0] {
			t.Fatalf("reported %s, channels %v", se.AttemptID, ids)
		}
		wantFail(t, tr, ids[0], "phase=pg", "reason=pg-auth", "sqlstate=28P01")
		if msg := se.Error(); !strings.Contains(msg, "sqlstate=28P01") || strings.Contains(msg, "password") {
			t.Errorf("Error() = %q", msg)
		}
		if rep := se.Report(); len(rep) == 0 || !slices.ContainsFunc(rep, func(s string) bool { return strings.Contains(s, "reason=pg-auth") }) {
			t.Errorf("Report() = %q, want the fail line", rep)
		}
		// SSHSessionStart on a direct route: ctx itself, err as is.
		if ctx, settle := (&ServerConn{}).SSHSessionStart(t.Context()); ctx != t.Context() || settle(stmt) != stmt {
			t.Error("direct SSHSessionStart changed the ctx or the error")
		}
		// A start that succeeds after a refused TLS, its session closed, then
		// settled with nil or a statement error: returned as is, A's fail
		// line written and none for the session's channel B.
		for _, res := range []error{nil, stmt} {
			l, _ := fakeLease(t, preferOpener(func(int) (ssh.Channel, <-chan *ssh.Request, error) { return stubChannel(&sshtest.PGStub{}) }), "127.0.0.1:5432")
			sc := &ServerConn{ssh: l}
			ctx, settle := sc.SSHSessionStart(t.Context())
			if err := pgxConnect(ctx, "host=127.0.0.1 user=u dbname=app sslmode=prefer", time.Minute, l.dial); err != nil {
				t.Fatal(err)
			}
			if got := settle(res); got != res {
				t.Errorf("settled %v to %v", res, got)
			}
			ids := tr.attempts("channel")
			wantFail(t, tr, ids[len(ids)-2], "phase=pg", "reason=pg-other")
			for _, s := range tr.fails() {
				if strings.Contains(s, ids[len(ids)-1]) {
					t.Errorf("the started session failed: %q", s)
				}
			}
		}
	})
	// A cancel's channel opened during the startup is never the reported
	// attempt.
	t.Run("cancel_during_startup", func(t *testing.T) {
		l, g := fakeLease(t, &scriptOpener{open: failing}, "127.0.0.1:5432")
		tr := captureTrace(t)
		ctx, settle := (&ServerConn{ssh: l}).SSHSessionStart(t.Context())
		err := start(t, ctx, l, "disable")
		c, cerr := l.dial(t.Context(), "pgms-ssh", fmt.Sprintf("%d/%s", g.id, "127.0.0.1:5432"))
		if cerr != nil {
			t.Fatal(cerr)
		}
		c.Close()
		se := final(t, settle(err), ReasonPGAuth)
		ids := tr.attempts("channel")
		if len(ids) != 2 || se.AttemptID != ids[0] {
			t.Fatalf("reported %s, channels %v (session's first)", se.AttemptID, ids)
		}
		wantFail(t, tr, ids[0], "phase=pg", "reason=pg-auth")
	})
	// sslmode=prefer: A refuses TLS, B fails authentication; B is reported
	// and A, handed to pgx, fails pg-other.
	t.Run("tls_fallback", func(t *testing.T) {
		l, _ := fakeLease(t, preferOpener(failing), "127.0.0.1:5432")
		tr := captureTrace(t)
		se := started(t, t.Context(), l, "prefer", ReasonPGAuth, 0)
		ids := tr.attempts("channel")
		if len(ids) != 2 || se.AttemptID != ids[1] {
			t.Fatalf("reported %s, channels %v", se.AttemptID, ids)
		}
		wantFail(t, tr, ids[0], "phase=pg", "reason=pg-other")
		wantFail(t, tr, ids[1], "phase=pg", "reason=pg-auth", "sqlstate=28P01")
	})
	// sslmode=prefer, a stalled startup: A, in progress at the deadline or
	// the cancel, is reported in phase pg — not the fallback B that pgx
	// dials with the expired context.
	for _, tc := range []struct{ name, reason string }{{"prefer_deadline", ReasonPGOther}, {"prefer_cancel", ReasonCanceled}} {
		t.Run(tc.name, func(t *testing.T) {
			tlsCfg, _, err := sshtest.SelfSignedTLS()
			if err != nil {
				t.Fatal(err)
			}
			// A takes TLS and stalls; pgx then dials B, its fallback.
			stub := &sshtest.PGStub{Script: sshtest.PGNeverAnswer, TLS: tlsCfg}
			o := &scriptOpener{open: func(int) (ssh.Channel, <-chan *ssh.Request, error) { return stubChannel(stub) }}
			if se, _, ids := stalled(t, o, stub, tc.reason); len(ids) != 2 || se.AttemptID != ids[0] {
				t.Fatalf("reported %s, channels %v", se.AttemptID, ids)
			}
		})
	}
	// sslmode=prefer, A refuses TLS and B stalls: B, in progress at the
	// deadline or the cancel, is reported; A, ended before it, fails
	// pg-other.
	for _, reason := range []string{ReasonCanceled, ReasonPGOther} {
		name := map[string]string{ReasonCanceled: "cancel", ReasonPGOther: "deadline"}[reason]
		t.Run("prefer_fallback_stalls/"+name, func(t *testing.T) {
			stub := &sshtest.PGStub{Script: sshtest.PGNeverAnswer}
			o := preferOpener(func(int) (ssh.Channel, <-chan *ssh.Request, error) { return stubChannel(stub) })
			se, tr, ids := stalled(t, o, stub, reason)
			if len(ids) != 2 || se.AttemptID != ids[1] {
				t.Fatalf("reported %s, channels %v", se.AttemptID, ids)
			}
			wantFail(t, tr, ids[0], "phase=pg", "reason=pg-other")
		})
	}
	// sslmode=prefer, cancelled while A's channel opens: A is reported in
	// phase channel, not the fallback B dialled after the cancel. Cancelled
	// between A's refused TLS and B's dial: no attempt was in progress, the
	// operation is reported in phase wait.
	t.Run("prefer_cancel_dials", func(t *testing.T) {
		for _, inOpen := range []bool{true, false} {
			opening, release := make(chan struct{}), make(chan struct{})
			o := preferOpener(failing)
			if inOpen {
				o = &scriptOpener{open: func(n int) (ssh.Channel, <-chan *ssh.Request, error) {
					if n == 0 {
						close(opening)
						<-release
						return nil, nil, &ssh.OpenChannelError{Reason: ssh.ConnectionFailed}
					}
					return failing(n)
				}}
			}
			l, _ := fakeLease(t, o, "127.0.0.1:5432")
			tr := captureTrace(t)
			ctx, cancel := context.WithCancel(t.Context())
			if inOpen {
				go func() { <-opening; cancel() }()
			}
			sc := &ServerConn{ssh: l}
			ctx, settle := sc.SSHSessionStart(ctx)
			var dials atomic.Int32
			// B's dial past the clock's resolution after A's end, the
			// cancel then when not during A's open.
			dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
				if dials.Add(1) > 1 {
					time.Sleep(30 * time.Millisecond)
					if !inOpen {
						cancel()
					}
				}
				return l.dial(ctx, network, addr)
			}
			err := pgxConnect(ctx, "host=127.0.0.1 user=u dbname=app sslmode=prefer", time.Minute, dial)
			time.Sleep(50 * time.Millisecond)
			se, ok := settle(err).(*SSHError)
			want, phase := tr.attempts("channel"), SSHPhaseChannel
			if !inOpen {
				want, phase = tr.attempts("connect"), SSHPhaseWait
			}
			if !ok || len(want) == 0 || se.AttemptID != want[0] || se.Phase != phase || se.Reason != ReasonCanceled {
				t.Errorf("inOpen=%v: settled %+v, want %v in %s\n%s", inOpen, se, want, phase, strings.Join(tr.all(), "\n"))
			}
			close(release)
			cancel()
		}
	})
	// pgx's fallback after a refused channel: the earlier final SSHError
	// in the joined error never hides the last attempt's failure.
	t.Run("refused_then_auth", func(t *testing.T) {
		o := &scriptOpener{open: func(n int) (ssh.Channel, <-chan *ssh.Request, error) {
			if n == 0 {
				return nil, nil, &ssh.OpenChannelError{Reason: ssh.ConnectionFailed}
			}
			return failing(n)
		}}
		l, _ := fakeLease(t, o, "127.0.0.1:5432")
		tr := captureTrace(t)
		se := started(t, t.Context(), l, "prefer", ReasonPGAuth, 0)
		if ids := tr.attempts("channel"); len(ids) != 2 || se.AttemptID != ids[1] {
			t.Fatalf("reported %s, channels %v", se.AttemptID, ids)
		}
	})
	// A user cancel during the startup is canceled, not pg-other.
	t.Run("canceled", func(t *testing.T) {
		stub := &sshtest.PGStub{Script: sshtest.PGNeverAnswer}
		t.Cleanup(stub.Close)
		l, _ := fakeLease(t, &scriptOpener{open: func(int) (ssh.Channel, <-chan *ssh.Request, error) { return stubChannel(stub) }}, "127.0.0.1:5432")
		captureTrace(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() {
			for len(stub.Startups()) == 0 && ctx.Err() == nil {
				time.Sleep(5 * time.Millisecond)
			}
			cancel()
		}()
		started(t, ctx, l, "disable", ReasonCanceled, 0)
	})
}

func TestProvisionalSSHErrorNeverReported(t *testing.T) {
	e := newSSHError(ReasonForwardingRefused, SSHPhaseChannel, errors.New(sshCanary))
	e.AttemptID = "0a1b2c3d"
	for _, err := range []error{e, fmt.Errorf("query.Open: %w", e)} {
		var se *SSHError
		if !errors.As(err, &se) || se.Report() != nil || se.Final() {
			t.Fatalf("provisional error reported: %#v", se)
		}
		if got := se.Error(); got != sshProvisionalText {
			t.Errorf("provisional Error() = %q, want the fixed text", got)
		}
	}
	report := []string{"ssh: attempt=0a1b2c3d phase=start result=ok dur_ms=0"}
	f := e.publish(report)
	report[0] = "changed"
	if !f.Final() || f.Error() == sshProvisionalText {
		t.Errorf("published error not final: %q", f.Error())
	}
	if got := f.Report(); !slices.Equal(got, []string{"ssh: attempt=0a1b2c3d phase=start result=ok dur_ms=0"}) {
		t.Errorf("Report() = %q, want the frozen snapshot", got)
	} else {
		got[0] = "changed"
		if f.Report()[0] == "changed" {
			t.Error("Report() exposes the frozen snapshot")
		}
	}
	if e.Final() || e.Report() != nil {
		t.Error("publish changed the provisional error")
	}
	t.Run("render", func(t *testing.T) {
		// query.Open and maintenance.Run both return pgmo OpenSession's
		// error as is: pgmo's prefix around pgx's connect error.
		pgxErr := pgxConnect(t.Context(), "host=db user=u dbname=app sslmode=disable", time.Second,
			func(context.Context, string, string) (net.Conn, error) { return nil, e })
		if pgxErr == nil {
			t.Fatal("precondition: the connect succeeded")
		}
		err := fmt.Errorf("pgmo: open session on %q: %w", "app", pgxErr)
		se, ok := errors.AsType[*SSHError](err)
		if !ok || se.Final() || se.Report() != nil {
			t.Fatalf("precondition: not the provisional error: %v", err)
		}
		if got := ErrText(RouteSSH, err); got != sshProvisionalText {
			t.Errorf("ErrText = %q, want the fixed text", got)
		}
		if got := fmt.Sprintf("%+v", Rendered(RouteSSH, err)); got != sshProvisionalText {
			t.Errorf("Rendered = %q, want the fixed text", got)
		}
	})
}

const egressCanary = "CANARY-e9f1"

// canaryErr carries the canary in its text and wraps inner.
type canaryErr struct{ inner error }

func (e *canaryErr) Error() string { return egressCanary + ": " + e.inner.Error() }
func (e *canaryErr) Unwrap() error { return e.inner }

// TestErrTextClasses: on SSH an error that is not an SSH one shows the
// server error's class or the fixed text. Direct is err.Error().
func TestErrTextClasses(t *testing.T) {
	err := fmt.Errorf("wrapped: %w", &canaryErr{pgmo.ErrNotFound})
	if got := ErrText(RouteSSH, err); got != "The operation failed." {
		t.Errorf("%q, want the fixed text", got)
	}
	if got := ErrText(RouteDirect, err); got != err.Error() {
		t.Errorf("direct: %q, want %q", got, err.Error())
	}

	pe := &pgconn.PgError{Severity: "ERROR", Code: "42501", Message: egressCanary, Detail: egressCanary}
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"server error", fmt.Errorf("%s: %w", egressCanary, pe), "The server refused the request (SQLSTATE 42501)"},
		{"malformed sqlstate", &pgconn.PgError{Code: "4250'" + egressCanary}, "The server refused the request."},
		{"server error over a sentinel", fmt.Errorf("%w: %w", pgmo.ErrNotFound, pe), "The server refused the request (SQLSTATE 42501)"},
		{"other", errors.New(egressCanary), "The operation failed."},
	} {
		if got := ErrText(RouteSSH, tc.err); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
		if got := ErrText(RouteDirect, tc.err); got != tc.err.Error() {
			t.Errorf("%s, direct: %q", tc.name, got)
		}
	}
}

// TestRenderedFormatsSafely: a rendered error shows its safe text under
// every verb and Error(), keeps its cause for errors.Is and a server error
// for errors.As with its safe fields only, and is the error itself on a
// direct route.
func TestRenderedFormatsSafely(t *testing.T) {
	pe := &pgconn.PgError{Code: "42501", Message: egressCanary}
	cause := fmt.Errorf("%s: %w", egressCanary, pe)
	err := Rendered(RouteSSH, cause)
	want := ErrText(RouteSSH, cause)
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
		if got := fmt.Sprintf(verb, err); strings.Contains(got, egressCanary) || got != want {
			t.Errorf("%s: %q, want %q", verb, got, want)
		}
	}
	if got := err.Error(); got != want {
		t.Errorf("Error(): %q, want %q", got, want)
	}
	if got := fmt.Sprintf("%T", err); got != "*db.RenderedError" {
		t.Errorf("%%T: %q", got)
	}
	if got, ok := errors.AsType[*pgconn.PgError](err); !ok || got.Code != pe.Code || got.Message != want || !errors.Is(err, pe) {
		t.Error("the cause is not reachable, or its server error not safe")
	}
	if Rendered(RouteSSH, err) != err {
		t.Error("an already rendered error was rendered again")
	}
	if Rendered(RouteDirect, cause) != cause {
		t.Error("direct: not the error itself")
	}
	if Rendered(RouteSSH, nil) != nil || Rendered(RouteDirect, nil) != nil {
		t.Error("nil is not nil")
	}
}

// TestMapDriverError: the mapper an SSH connection installs in pgmo
// (D158, D160) passes a statement's bare server error and the context and
// no-rows sentinels as they are, and renders any other driver error — a
// startup's server error under a connect error included — keeping its
// cause, errors.As finding only a server error's safe fields.
func TestMapDriverError(t *testing.T) {
	pe := &pgconn.PgError{Code: "42501", Severity: "ERROR", Message: egressCanary, Detail: egressCanary, Hint: egressCanary}
	for _, err := range []error{nil, context.Canceled, context.DeadlineExceeded, pgx.ErrNoRows, pe} {
		if got := MapDriverError(err); got != err {
			t.Errorf("%v: %v, want it as it is", err, got)
		}
	}
	got := MapDriverError(&pgconn.ConnectError{Config: &pgconn.Config{Host: egressCanary}})
	if strings.Contains(got.Error(), egressCanary) || got.Error() != failedText {
		t.Errorf("connect error: %q", got)
	}
	if MapDriverError(got) != got {
		t.Error("an already mapped error was mapped again")
	}
	wrapped := MapDriverError(fmt.Errorf("startup: %w", pe))
	cause, ok := errors.AsType[*pgconn.PgError](wrapped)
	if wrapped.Error() != "The server refused the request (SQLSTATE 42501)" || !ok || cause.Code != "42501" ||
		cause.Severity != "ERROR" || strings.Contains(fmt.Sprintf("%+v", *cause), egressCanary) {
		t.Errorf("startup server error: %q, cause %+v", wrapped, cause)
	}

	// A statement's prepare failure, pgx's PrepareError over the server's
	// error, passes as it is (D160), bare or inside pgx's own wrapper.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	pg := &sshtest.PGFake{Database: "app", Answer: func(string) (sshtest.Reply, bool) {
		return sshtest.Reply{Err: sshtest.Error("42601", egressCanary), AtParse: true}, true
	}}
	go func() {
		if c, err := l.Accept(); err == nil {
			pg.Serve(c)
		}
	}()
	host, port, _ := net.SplitHostPort(l.Addr().String())
	conn, err := pgconn.Connect(t.Context(), "host="+host+" port="+port+" user=u dbname=app sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	_, prepErr := conn.Prepare(t.Context(), "", "SELEC 1", nil)
	if _, ok := prepErr.(*pgconn.PrepareError); !ok {
		t.Fatalf("prepare: %T %v", prepErr, prepErr)
	}
	for _, err := range []error{prepErr, fmt.Errorf("statement description failed: %w", prepErr)} {
		if got := MapDriverError(err); got != err || !strings.Contains(got.Error(), egressCanary) {
			t.Errorf("prepare failure %q mapped to %q", err, got)
		}
	}

	// The same prepare failure in an AfterConnect is a connect error's,
	// which may name the bastion: rendered.
	cfg, err := pgconn.ParseConfig("host=" + host + " port=" + port + " user=u dbname=app sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	cfg.AfterConnect = func(ctx context.Context, c *pgconn.PgConn) error {
		_, err := c.Prepare(ctx, "", "SELEC 1", nil)
		return err
	}
	go func() {
		if c, err := l.Accept(); err == nil {
			pg.Serve(c)
		}
	}()
	if c, err := pgconn.ConnectConfig(t.Context(), cfg); err == nil {
		c.Close(context.Background())
		t.Fatal("the AfterConnect's prepare failure did not fail the connect")
	} else if _, ok := errors.AsType[*pgconn.PrepareError](err); !ok {
		t.Fatalf("connect: %T %v, want a prepare failure inside", err, err)
	} else if got := MapDriverError(err); strings.Contains(got.Error(), egressCanary) || got.Error() != "The server refused the request (SQLSTATE 42601)" {
		t.Errorf("connect-time prepare failure mapped to %q", got)
	}

	// errors.As finds only a well-formed SQLSTATE and an allowlisted
	// severity, the first of the unlocalized and localized one.
	for _, tc := range []struct {
		pe       *pgconn.PgError
		code     string
		severity string
	}{
		{&pgconn.PgError{Code: egressCanary, Severity: "ERROR", SeverityUnlocalized: "ERROR"}, "", "ERROR"},
		{&pgconn.PgError{Code: "28000", Severity: "FATAL", SeverityUnlocalized: egressCanary}, "28000", "FATAL"},
		{&pgconn.PgError{Code: "28000", Severity: egressCanary}, "28000", ""},
	} {
		cause, ok := errors.AsType[*pgconn.PgError](MapDriverError(fmt.Errorf("startup: %w", tc.pe)))
		if !ok || cause.Code != tc.code || cause.Severity != tc.severity || cause.SeverityUnlocalized != tc.severity {
			t.Errorf("%+v: errors.As found %+v, want code %q severity %q", *tc.pe, cause, tc.code, tc.severity)
		}
	}
}
