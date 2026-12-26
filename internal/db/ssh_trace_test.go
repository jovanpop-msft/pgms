package db

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/pgms/internal/db/sshtest"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// traceLines is a sink collecting the recorder's lines.
type traceLines struct{ lines []string }

func (s *traceLines) sink(line string) { s.lines = append(s.lines, line) }

// of is the lines of attempt id.
func (s *traceLines) of(id string) []string {
	var out []string
	for _, l := range s.lines {
		if strings.HasPrefix(l, "ssh: attempt="+id+" ") {
			out = append(out, l)
		}
	}
	return out
}

// fails is the result=fail lines.
func (s *traceLines) fails() []string {
	var out []string
	for _, l := range s.lines {
		if strings.Contains(l, " result=fail ") {
			out = append(out, l)
		}
	}
	return out
}

var traceLinePattern = regexp.MustCompile(`^ssh: attempt=[0-9a-f]{8} phase=[a-z]+ result=(ok|fail) dur_ms=[0-9]+( |$)`)

func TestSSHChannelAttemptIDMatches(t *testing.T) {
	t.Run("recorder", func(t *testing.T) {
		var s traceLines
		r := newAttemptRecorder("connect", s.sink)
		ctx := withRecorder(context.Background(), r)
		// The DialFunc finds the operation's recorder in its context.
		dial := func(ctx context.Context) error {
			rec := recorderFrom(ctx)
			sess := rec.start("connect", nil)
			sess.ok()
			sess.enter(SSHPhaseHandshake)
			sess.ok()
			sess.enter(SSHPhaseHostKey)
			sess.ok()
			sess.enter(SSHPhaseAuth)
			sess.ok()
			sess.done()
			ch := rec.start("channel", sess)
			return ch.fail(ReasonForwardingRefused, SSHPhaseChannel, errors.New(sshCanary),
				SSHField{"dest", "db:5432"}, SSHField{"reject", "Prohibited"})
		}
		err := r.commit(fmt.Errorf("pgx: %w", dial(ctx)), time.Time{})
		if err == nil {
			t.Fatal("commit returned no error")
		}

		op := r.op.id
		var sess, ch *sshAttempt
		for _, a := range r.attempts {
			switch a.kind {
			case "channel":
				ch = a
			case "connect":
				if a != r.op {
					sess = a
				}
			}
		}
		if sess == nil || ch == nil || len(r.channels) != 1 || r.channels[0] != ch {
			t.Fatalf("attempts not registered: %+v", r.attempts)
		}
		ids := map[string]bool{op: true, sess.id: true, ch.id: true}
		if len(ids) != 3 {
			t.Fatalf("attempt ids not distinct: %s %s %s", op, sess.id, ch.id)
		}
		for _, l := range s.lines {
			if !traceLinePattern.MatchString(l) {
				t.Errorf("malformed line %q", l)
			}
			if strings.Contains(l, sshCanary) {
				t.Errorf("cause text traced: %q", l)
			}
		}
		if got := s.of(ch.id); len(got) == 0 || !strings.HasSuffix(got[0], " kind=channel parent="+op+" session="+sess.id) {
			t.Errorf("channel start line: %q", got)
		}
		if got := s.of(sess.id); len(got) == 0 || !strings.HasSuffix(got[0], " kind=connect parent="+op) {
			t.Errorf("session start line: %q", got)
		}
		fails := s.fails()
		if len(fails) != 1 || !strings.HasPrefix(fails[0], "ssh: attempt="+ch.id+" phase=channel result=fail ") ||
			!strings.Contains(fails[0], " reason=ssh-forwarding-refused dest=db:5432 reject=Prohibited") {
			t.Errorf("fail lines %q, want one for the channel attempt %s", fails, ch.id)
		}
		if err.AttemptID != ch.id || err.ParentAttempt != op || err.SessionAttempt != sess.id ||
			err.Reason != ReasonForwardingRefused || err.Phase != SSHPhaseChannel || !err.Final() {
			t.Errorf("error %+v, want channel %s parent %s session %s", err, ch.id, op, sess.id)
		}
	})
}

func TestSSHTracePhasesPerFailureClass(t *testing.T) {
	t.Run("core", func(t *testing.T) {
		// Each class drives the attempts as the transport would and returns
		// what reaches the operation boundary, and its deadline.
		type run func(r *AttemptRecorder) (time.Time, error)
		session := func(r *AttemptRecorder, phases ...SSHPhase) *sshAttempt {
			a := r.start("connect", nil)
			for _, p := range phases {
				a.ok()
				a.enter(p)
			}
			return a
		}
		channel := func(r *AttemptRecorder) *sshAttempt {
			s := session(r, SSHPhaseHandshake, SSHPhaseHostKey, SSHPhaseAuth)
			s.ok()
			s.done()
			return r.start("channel", s)
		}
		handedOff := func(r *AttemptRecorder) *sshAttempt {
			ch := channel(r)
			ch.ok()
			ch.handoff()
			return ch
		}
		for _, c := range []struct {
			name, phase, reason, fields string
			run                         run
		}{
			{"dns", "tcp", ReasonUnreachable, " err=dns", func(r *AttemptRecorder) (time.Time, error) {
				return time.Time{}, session(r).fail(ReasonUnreachable, SSHPhaseTCP, errors.New(sshCanary), SSHField{"err", "dns"})
			}},
			{"tcp_refused", "tcp", ReasonUnreachable, " err=refused", func(r *AttemptRecorder) (time.Time, error) {
				return time.Time{}, session(r).fail(ReasonUnreachable, SSHPhaseTCP, errors.New(sshCanary), SSHField{"err", "refused"})
			}},
			{"timeout_handshake", "handshake", ReasonTimeout, "", func(r *AttemptRecorder) (time.Time, error) {
				session(r, SSHPhaseHandshake)
				return time.Now(), context.DeadlineExceeded
			}},
			{"timeout_pg", "pg", ReasonPGOther, "", func(r *AttemptRecorder) (time.Time, error) {
				handedOff(r)
				return time.Now(), fmt.Errorf("connect: %w", context.DeadlineExceeded)
			}},
			{"timeout_wait", "wait", ReasonTimeout, "", func(r *AttemptRecorder) (time.Time, error) {
				return time.Now(), context.DeadlineExceeded
			}},
			{"host_key", "hostkey", ReasonHostKeyMismatch, "", func(r *AttemptRecorder) (time.Time, error) {
				return time.Time{}, session(r, SSHPhaseHandshake, SSHPhaseHostKey).fail(ReasonHostKeyMismatch, SSHPhaseHostKey, errors.New(sshCanary))
			}},
			{"ssh_auth", "auth", ReasonAuthFailed, " auth_outcome=exhausted", func(r *AttemptRecorder) (time.Time, error) {
				return time.Time{}, session(r, SSHPhaseHandshake, SSHPhaseHostKey, SSHPhaseAuth).fail(ReasonAuthFailed, SSHPhaseAuth, errors.New(sshCanary), SSHField{"auth_outcome", "exhausted"})
			}},
			{"forwarding_refused", "channel", ReasonForwardingRefused, " reject=Prohibited", func(r *AttemptRecorder) (time.Time, error) {
				return time.Time{}, channel(r).fail(ReasonForwardingRefused, SSHPhaseChannel, errors.New(sshCanary), SSHField{"reject", "Prohibited"})
			}},
			{"target_unreachable", "channel", ReasonTargetUnreachable, " reject=ConnectionFailed", func(r *AttemptRecorder) (time.Time, error) {
				return time.Time{}, channel(r).fail(ReasonTargetUnreachable, SSHPhaseChannel, errors.New(sshCanary), SSHField{"reject", "ConnectionFailed"})
			}},
			{"tls", "pg", ReasonPGTLS, " stage=tls", func(r *AttemptRecorder) (time.Time, error) {
				handedOff(r)
				return time.Time{}, fmt.Errorf("pgconn: %w", x509.UnknownAuthorityError{})
			}},
			{"tls_cert_name", "pg", ReasonPGCertName, " stage=cert", func(r *AttemptRecorder) (time.Time, error) {
				handedOff(r)
				return time.Time{}, fmt.Errorf("pgconn: %w", x509.HostnameError{Host: sshCanary})
			}},
			{"pg_auth", "pg", ReasonPGAuth, " stage=auth sqlstate=28P01", func(r *AttemptRecorder) (time.Time, error) {
				handedOff(r)
				return time.Time{}, fmt.Errorf("pgconn: %w", &pgconn.PgError{Severity: "FATAL", Code: "28P01", Message: sshCanary})
			}},
			// Bytes on a channel never handed off do not make it pg's.
			{"written_not_handed_off", "channel", ReasonPGOther, "", func(r *AttemptRecorder) (time.Time, error) {
				ch := channel(r)
				ch.ok()
				client, server := net.Pipe()
				defer client.Close()
				defer server.Close()
				go io.Copy(io.Discard, server)
				if _, err := (&tunnelConn{Conn: client, att: ch}).Write(make([]byte, 64)); err != nil {
					return time.Time{}, err
				}
				return time.Time{}, fmt.Errorf("pgconn: %w", &pgconn.PgError{Severity: "FATAL", Code: "28P01", Message: sshCanary})
			}},
		} {
			t.Run(c.name, func(t *testing.T) {
				var s traceLines
				r := newAttemptRecorder("connect", s.sink)
				deadline, failure := c.run(r)
				err := r.commit(failure, deadline)
				fails := s.fails()
				if len(fails) != 1 {
					t.Fatalf("fail lines %q, want 1", fails)
				}
				want := fmt.Sprintf("ssh: attempt=%s phase=%s result=fail ", err.AttemptID, c.phase)
				if !strings.HasPrefix(fails[0], want) || !strings.Contains(fails[0], " reason="+c.reason+c.fields) {
					t.Errorf("fail line %q, want %q… reason=%s%s", fails[0], want, c.reason, c.fields)
				}
				if err.Reason != c.reason || string(err.Phase) != c.phase {
					t.Errorf("error %s/%s, want %s/%s", err.Phase, err.Reason, c.phase, c.reason)
				}
				for _, l := range s.lines {
					if strings.Contains(l, sshCanary) || !traceLinePattern.MatchString(l) {
						t.Errorf("line %q", l)
					}
				}
			})
		}
	})
}

func TestSSHTraceLineFormat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s traceLines
		r := newAttemptRecorder("connect", s.sink)
		a := r.start("channel", nil, SSHField{"route", ""}, SSHField{"gen", "7"})
		if got := s.of(a.id)[0]; !strings.HasSuffix(got, " kind=channel parent="+r.op.id+" gen=7") {
			t.Errorf("start line %q: fields out of order or an empty one written", got)
		}
		for range 70 {
			a.ok(SSHField{"slots", "1/0/0"})
		}
		b := r.start("channel", nil)
		a.hold()
		d := time.Now()
		time.Sleep(time.Second)
		se := r.commit(context.DeadlineExceeded, d)
		if se.AttemptID != b.id {
			t.Fatalf("reported %s, want the attempt in progress at D", se.AttemptID)
		}
		// A's open settles after the commit: its candidate is late.
		a.unhold(newSSHError(ReasonForwardingRefused, SSHPhaseChannel, errors.New(sshCanary)))
		lines := s.of(a.id)
		if len(lines) != sshMaxLines {
			t.Fatalf("%d lines, want the %d-line cap", len(lines), sshMaxLines)
		}
		fail, last := lines[len(lines)-2], lines[len(lines)-1]
		if !strings.Contains(fail, " result=fail ") || !strings.Contains(fail, " reason=canceled") {
			t.Errorf("terminal line %q", fail)
		}
		if !strings.HasPrefix(last, "ssh: attempt="+a.id+" phase=session result=ok dur_ms=1000 event=cleanup dropped=9 late=1") ||
			strings.Contains(last, "reason=") {
			t.Errorf("cleanup line %q", last)
		}
		if got := s.of(b.id); len(got) != 2 || strings.Contains(strings.Join(got, "\n"), "event=") {
			t.Errorf("an attempt with nothing late has a bookkeeping line: %q", got)
		}

		// corr: the identity candidate is not the last DialFunc call's.
		s.lines = nil
		r = newAttemptRecorder("connect", s.sink)
		c1, c2 := r.start("channel", nil), r.start("channel", nil)
		c2.fail(ReasonForwardingRefused, SSHPhaseChannel, errors.New("x"))
		se = r.commit(c1.fail(ReasonChannelRefused, SSHPhaseChannel, errors.New("x")), time.Time{})
		if se.AttemptID != c2.id || se.Reason != ReasonForwardingRefused {
			t.Errorf("reported %s %s, want the last start %s with its own %s", se.AttemptID, se.Reason, c2.id, ReasonForwardingRefused)
		}
		got := s.of(c2.id)
		if !strings.HasSuffix(got[len(got)-1], " phase=session result=ok dur_ms=0 event=cleanup corr=mismatch") {
			t.Errorf("no corr=mismatch on the reported attempt: %q", got)
		}
		if got := s.of(c1.id); !strings.Contains(got[len(got)-1], " reason=ssh-channel-refused") {
			t.Errorf("the identity attempt's own terminal line: %q", got)
		}

		// corr with no candidate on the last channel: the identity
		// attempt is reported and carries the mismatch.
		s.lines = nil
		r = newAttemptRecorder("connect", s.sink)
		c1, c2 = r.start("channel", nil), r.start("channel", nil)
		se = r.commit(c1.fail(ReasonChannelRefused, SSHPhaseChannel, errors.New("x")), time.Time{})
		if se.AttemptID != c1.id {
			t.Errorf("reported %s, want the identity attempt %s", se.AttemptID, c1.id)
		}
		if got := s.of(c1.id); got[len(got)-1] != "ssh: attempt="+c1.id+" phase=session result=ok dur_ms=0 event=cleanup corr=mismatch" {
			t.Errorf("no corr=mismatch on the identity attempt: %q", got)
		}
		if got := s.of(c2.id); strings.Contains(strings.Join(got, "\n"), "corr=") {
			t.Errorf("corr on the candidate-less attempt: %q", got)
		}

		// Past the terminal line a session event is still written, a
		// phase line is not.
		s.lines = nil
		c1.ok(SSHField{"slots", "1/0/0"})
		c1.event(SSHField{"event", "retire"})
		if len(s.lines) != 1 || s.lines[0] != "ssh: attempt="+c1.id+" phase=session result=ok dur_ms=0 event=retire" {
			t.Errorf("lines past the terminal line %q", s.lines)
		}
	})
}

// canaryFixture is a fixture whose connect fails at PostgreSQL with a
// canary planted in every secret the contract lists.
func canaryFixture(t *testing.T) *tunnelFixture {
	f := newTunnelFixture(t)
	f.stub.Script = sshtest.PGFail
	f.conn.Password = sshCanary + "-db"
	f.conn.ExtraProperties = "search_path=" + sshCanary + "-extra"
	t.Setenv("PGPASSWORD", sshCanary+"-pgpassword")
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(os.TempDir(), sshCanary+"-sock"))
	return f
}

// wantNoCanary checks the trace, the final error's text and its report.
func wantNoCanary(t *testing.T, tr *traceLog, err error, also ...string) *SSHError {
	t.Helper()
	se := asSSH(t, err)
	if !se.Final() || len(se.Report()) == 0 {
		t.Fatalf("error not final or without a report: %v", err)
	}
	for _, text := range []string{strings.Join(tr.all(), "\n"), se.Error(), strings.Join(se.Report(), "\n")} {
		for _, c := range append([]string{sshCanary}, also...) {
			if strings.Contains(text, c) {
				t.Errorf("%q leaked:\n%s", c, text)
			}
		}
	}
	return se
}

func TestSSHTraceNoSecretsCanary(t *testing.T) {
	f := canaryFixture(t)
	tr := captureTrace(t)
	_, err := Connect(t.Context(), f.conn, RoleQuery)
	home, _ := os.UserHomeDir()
	se := wantNoCanary(t, tr, err, f.conn.SSH.KeyFile, home)
	if se.Reason != ReasonPGAuth || !strings.Contains(strings.Join(se.Report(), "\n"), "env: agent_sock=set") {
		t.Errorf("reason %s, report:\n%s", se.Reason, strings.Join(se.Report(), "\n"))
	}
}

func TestSSHTracePeerTextOmitted(t *testing.T) {
	f := newTunnelFixture(t)
	f.srv.Faults.Banner = sshCanary + "-banner"
	f.srv.Faults.Reject, f.srv.Faults.RejectMessage = ssh.Prohibited, sshCanary+"-reject"
	tr := captureTrace(t)
	_, err := Connect(t.Context(), f.conn, RoleQuery)
	se := wantNoCanary(t, tr, err)
	text := strings.Join(tr.all(), "\n")
	if se.Reason != ReasonForwardingRefused || !strings.Contains(text, fmt.Sprintf(" banner_len=%d", len(f.srv.Faults.Banner))) ||
		!strings.Contains(text, fmt.Sprintf(" reject=Prohibited reject_msg_len=%d", len(f.srv.Faults.RejectMessage))) {
		t.Errorf("reason %s, lengths and codes missing:\n%s", se.Reason, text)
	}
	// A disconnect message reaches the boundary only as an opaque cause.
	var s traceLines
	r := newAttemptRecorder("connect", s.sink)
	a := r.start("connect", nil)
	e := r.commit(a.fail(ReasonHandshakeFailed, SSHPhaseHandshake, errors.New("ssh: disconnect, reason 2: "+sshCanary)), time.Time{})
	if strings.Contains(e.Error()+strings.Join(e.Report(), "\n")+strings.Join(s.lines, "\n"), sshCanary) || len(e.Report()) == 0 {
		t.Errorf("disconnect text leaked or no report: %v %q", e, e.Report())
	}
}

func TestSSHTraceRetentionBounded(t *testing.T) {
	var last string
	for range 40 {
		r := newAttemptRecorder("connect", func(string) {})
		for range 70 {
			r.op.ok()
		}
		r.commit(nil, time.Time{})
		last = r.op.id
	}
	kept := sshRetained()
	if len(kept) != sshRetainedMax {
		t.Fatalf("%d attempts retained, want %d", len(kept), sshRetainedMax)
	}
	for _, lines := range kept {
		if len(lines) > sshMaxLines {
			t.Errorf("%d lines retained for one attempt", len(lines))
		}
	}
	if got := kept[len(kept)-1]; len(got) == 0 || !strings.HasPrefix(got[0], "ssh: attempt="+last+" ") {
		t.Errorf("the newest attempt is not kept last: %q", got)
	}
}

func TestHostKeyMismatchHintRendering(t *testing.T) {
	t.Run("hint", func(t *testing.T) {
		const tok = "[bastion.example.com]:2222"
		for _, tc := range []struct {
			name, goos, reason, store, path string
			line                            int
			want                            []string
			not                             string
		}{
			{"unix_pgms", "linux", ReasonHostKeyMismatch, storePGMS, "/home/me/.config/pgms/known_hosts", 3,
				[]string{`ssh-keygen -R '[bastion.example.com]:2222' -f '/home/me/.config/pgms/known_hosts'`}, ""},
			{"unix_quote", "darwin", ReasonHostKeyRevoked, storePGMS, "/home/o'neil/pgms/known_hosts", 1,
				[]string{`-f '/home/o'\''neil/pgms/known_hosts'`}, ""},
			{"windows_pgms", "windows", ReasonHostKeyMismatch, storePGMS, `C:\Users\me\AppData\Roaming\pgms\known_hosts`, 3,
				[]string{`ssh-keygen -R "[bastion.example.com]:2222" -f "C:\Users\me\AppData\Roaming\pgms\known_hosts"`}, ""},
			{"windows_unsafe", "windows", ReasonHostKeyMismatch, storePGMS, `C:\Users\100%\pgms\known_hosts`, 3,
				[]string{"token=" + tok, `store="C:\\Users\\100%\\pgms\\known_hosts"`}, "ssh-keygen"},
			{"user", "linux", ReasonHostKeyMismatch, storeUser, "/home/me/.ssh/known_hosts", 12,
				[]string{"/home/me/.ssh/known_hosts:12", "fix it there"}, "ssh-keygen"},
			{"system", "linux", ReasonHostKeyMismatch, storeSystem, "/etc/ssh/ssh_known_hosts", 4,
				[]string{"/etc/ssh/ssh_known_hosts:4"}, "ssh-keygen"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				old := hintGOOS
				hintGOOS = tc.goos
				defer func() { hintGOOS = old }()
				e := newSSHError(tc.reason, SSHPhaseHostKey, errors.New(sshCanary))
				e.Store, e.StorePath, e.StoreLine, e.token = tc.store, tc.path, tc.line, tok
				if strings.Contains(e.Error(), "ssh-keygen") {
					t.Error("a provisional error renders the hint")
				}
				msg := e.publish(nil).Error()
				for _, w := range tc.want {
					if !strings.Contains(msg, w) {
						t.Errorf("%q lacks %q", msg, w)
					}
				}
				if tc.not != "" && strings.Contains(msg, tc.not) || strings.Contains(msg, sshCanary) || strings.Contains(msg, "\n") {
					t.Errorf("%q", msg)
				}
			})
		}
		// A real mismatch on a pgMS pin carries the endpoint's token.
		f := newTunnelFixture(t)
		dir, _ := os.UserConfigDir()
		store := filepath.Join(dir, "pgms", "known_hosts")
		addr := endpointDial(f.conn.SSH.Host, f.conn.SSH.Port)
		_, k, _ := ed25519.GenerateKey(rand.Reader)
		other, _ := ssh.NewSignerFromKey(k)
		if err := os.WriteFile(store, []byte(knownhosts.Line([]string{knownhosts.Normalize(addr)}, other.PublicKey())+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Connect(t.Context(), f.conn, RoleQuery)
		se := asSSH(t, err)
		if se.Reason != ReasonHostKeyMismatch || !strings.Contains(se.Error(), "ssh-keygen -R "+hintQuote(knownhosts.Normalize(addr))+" -f "+hintQuote(store)) {
			t.Errorf("mismatch: %v", se)
		}
	})
}

func TestSSHReportFrozenAtPublish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		home := clearLibpqEnv(t)
		t.Setenv("XDG_CONFIG_HOME", home)
		var s traceLines
		r := newAttemptRecorder("connect", s.sink)
		sess := r.start("connect", nil)
		sess.ok()
		sess.done()
		ch := r.start("channel", sess)
		late := r.start("channel", sess)
		d := time.Now()
		time.Sleep(time.Second)
		// A candidate after D, before the commit, is late all the same.
		late.fail(ReasonForwardingRefused, SSHPhaseChannel, errors.New("x"))
		p := ch.fail(ReasonTimeout, SSHPhaseChannel, context.DeadlineExceeded)
		if p.Report() != nil {
			t.Fatal("a provisional error has a report")
		}
		se := r.commit(p, d)
		rep := se.Report()
		if len(rep) < 7 || !strings.HasPrefix(rep[0], "pgMS SSH diagnostics — attempt "+ch.id+" — ") ||
			!strings.HasPrefix(rep[1], "env: pgms=") || !strings.HasPrefix(rep[2], "env: store.pgms=") || !strings.Contains(rep[2], "~") ||
			!strings.Contains(strings.Join(rep, "\n"), "env: agent_sock=") ||
			!strings.Contains(strings.Join(rep, "\n"), "env: attempt="+ch.id+" parent="+r.op.id+" session="+sess.id) {
			t.Fatalf("report header:\n%s", strings.Join(rep, "\n"))
		}
		body := strings.Join(rep, "\n")
		for _, l := range append(append(s.of(r.op.id), s.of(sess.id)...), s.of(ch.id)...) {
			if !strings.Contains(body, l) {
				t.Errorf("report lacks %q", l)
			}
		}
		if strings.Contains(body, "attempt="+late.id) || !strings.Contains(strings.Join(s.of(late.id), "\n"), "event=cleanup late=1") {
			t.Errorf("another attempt in the report, or its late candidate not counted:\n%s", strings.Join(s.lines, "\n"))
		}
		ch.ok()
		ch.event(SSHField{"event", "retire"})
		if got := se.Report(); strings.Join(got, "\n") != body {
			t.Error("the report changed after publication")
		}
	})
}

// TestSSHReportReadsNoFile: the report takes the store files' states from
// the last refresh; a stalled disk never delays the commit.
func TestSSHReportReadsNoFile(t *testing.T) {
	f := newTunnelFixture(t)
	sc, err := Connect(t.Context(), f.conn, RoleQuery)
	if err != nil {
		t.Fatal(err)
	}
	sc.Close()
	ts, _ := newTrustStore()
	stall, open := make(chan struct{}), ts.openDir
	ts.openDir = func(p string) (trustFS, error) { <-stall; return open(p) }
	t.Cleanup(func() { close(stall); ts.openDir = open })
	r := newAttemptRecorder("connect", func(string) {})
	done := make(chan *SSHError, 1)
	go func() { done <- r.commit(r.op.fail(ReasonUnreachable, SSHPhaseTCP, errors.New("x")), time.Time{}) }()
	select {
	case se := <-done:
		if rep := strings.Join(se.Report(), "\n"); !strings.Contains(rep, " exists=yes perm=ok marker=") {
			t.Errorf("report:\n%s", rep)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the commit waited on the disk")
	}
}

// TestSSHLoginOutlivesCommit: a login outliving its operation's commit
// writes no phase line after its attempt's terminal line, and an attempt
// it starts later gets exactly one terminal line of its own.
func TestSSHLoginOutlivesCommit(t *testing.T) {
	var s traceLines
	r := newAttemptRecorder("connect", s.sink)
	a := r.start("connect", nil)
	r.commit(context.Canceled, time.Time{})
	a.ok()
	a.fail(ReasonAuthFailed, SSHPhaseAuth, errors.New("x"))
	if got := s.of(a.id); len(got) != 2 || !strings.Contains(got[1], " result=fail ") {
		t.Errorf("committed attempt: %q, want its start and one terminal line", got)
	}
	b := r.start("connect", nil)
	b.fail(ReasonUnreachable, SSHPhaseTCP, errors.New("x"))
	b.fail(ReasonTimeout, SSHPhaseTCP, errors.New("x"))
	if got := s.of(b.id); len(got) != 2 || !strings.HasSuffix(got[1], " reason="+ReasonUnreachable) {
		t.Errorf("late attempt: %q, want its start and one terminal line", got)
	}
}
