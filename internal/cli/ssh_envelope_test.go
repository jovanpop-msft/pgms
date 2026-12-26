package cli

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db/sshtest"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// The bastion refuses the connection: a final SSH error, whose reason and
// attempt id the envelope carries and --verbose's trace matches.
func TestCLISSHErrorEnvelope(t *testing.T) {
	sshHome(t)
	saveSSH(t, "tun", config.SSHAuthPassword)
	h := &sshHarness{}
	r := h.run(t, "server", "info", "-p", "tun", "-o", "json", "--verbose")
	e := firstError(t, envelope(t, r.stdout))
	id, _ := e["attemptId"].(string)
	if r.exit != 3 || e["code"] != "CONNECTION_FAILED" || e["reason"] != "ssh-unreachable" || id == "" {
		t.Fatalf("exit %d, %v", r.exit, e)
	}
	// The error line names the attempt; the trace adds its own lines.
	if strings.Count(r.stderr, "attempt="+id) < 2 {
		t.Errorf("no trace line for attempt %s:\n%s", id, r.stderr)
	}
	if strings.Contains(r.stdout, "ssh-secret") || strings.Contains(r.stderr, "ssh-secret") {
		t.Error("the SSH password in the output")
	}
	if r := h.run(t, "server", "info", "-p", "tun", "-o", "json"); strings.Count(r.stderr, "attempt=") > 1 {
		t.Errorf("a trace without --verbose:\n%s", r.stderr)
	}
}

func TestCLIJSONErrorReason(t *testing.T) {
	sshHome(t)
	saveSSH(t, "tun", config.SSHAuthPassword)
	r := (&sshHarness{}).run(t, "server", "info", "-p", "tun")
	if !strings.Contains(r.stdout, "REASON") || !strings.Contains(r.stdout, "ssh-unreachable") || !strings.Contains(r.stdout, "ATTEMPT") {
		t.Errorf("text output lacks the reason:\n%s", r.stdout)
	}
	// A direct failure has neither field.
	r = (&sshHarness{}).run(t, "server", "info", "-o", "json", "--server", "127.0.0.1", "--port", "1")
	if strings.Contains(r.stdout, `"reason"`) || strings.Contains(r.stdout, `"attemptId"`) {
		t.Errorf("a direct error with SSH fields:\n%s", r.stdout)
	}
}

// tunnelTest is profile test tun within timeout seconds, traced.
func tunnelTest(t *testing.T, timeout string) runResult {
	t.Helper()
	return (&sshHarness{}).run(t, "profile", "test", "tun", "-o", "json", "--connect-timeout", timeout, "--verbose")
}

// wantFailLine checks r's error as wantSSHError does and returns the
// --verbose trace's fail line of its attemptId, which holds each of want.
func wantFailLine(t *testing.T, r runResult, exit int, code, reason string, want ...string) string {
	t.Helper()
	wantSSHError(t, r, exit, code, reason)
	id, _ := firstError(t, envelope(t, r.stdout))["attemptId"].(string)
	for _, l := range strings.Split(r.stderr, "\n") {
		if id != "" && strings.Contains(l, "ssh: attempt="+id+" ") && strings.Contains(l, " result=fail") {
			for _, w := range want {
				if !strings.Contains(l, " "+w) {
					t.Errorf("fail line %q lacks %q", l, w)
				}
			}
			return l
		}
	}
	t.Fatalf("no fail line for attempt %q:\n%s", id, r.stderr)
	return ""
}

// traceIDs is the ids of the attempts of kind the trace in stderr started,
// in order.
func traceIDs(stderr, kind string) []string {
	var ids []string
	for _, l := range strings.Split(stderr, "\n") {
		if i := strings.Index(l, "ssh: attempt="); i >= 0 && strings.Contains(l, " kind="+kind+" ") {
			ids = append(ids, strings.Fields(l[i+len("ssh: attempt="):])[0])
		}
	}
	return ids
}

func TestSSHTimeoutReasonPerPhase(t *testing.T) {
	t.Run("cli", func(t *testing.T) {
		for _, tc := range []struct {
			name, phase string
			faults      sshtest.Faults
			front       func(*testing.T, string) string
		}{
			// TEST-NET-1 never answers the SYN.
			{"tcp", "tcp", sshtest.Faults{}, func(*testing.T, string) string { return "192.0.2.1:22" }},
			{"handshake", "handshake", sshtest.Faults{Stall: sshtest.StallHandshake}, nil},
			{"channel", "channel", sshtest.Faults{WithholdOpen: true}, nil},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret", Faults: tc.faults}, func(tn *tunnel) { tn.front = tc.front })
				wantFailLine(t, tunnelTest(t, "1"), 6, "TIMEOUT", "ssh-timeout", "phase="+tc.phase)
			})
		}
	})
}

func TestSSHHandshakeFailedReason(t *testing.T) {
	t.Run("cli", func(t *testing.T) {
		cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"}, func(tn *tunnel) {
			tn.front = func(t *testing.T, addr string) string {
				p := &sshtest.Proxy{Target: addr, CorruptKEXInit: true}
				a, err := p.Start()
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(p.Close)
				return a
			}
		})
		wantFailLine(t, tunnelTest(t, "5"), 3, "CONNECTION_FAILED", "ssh-handshake-failed", "phase=handshake")
	})
}

func TestSSHAuthStallTimeout(t *testing.T) {
	t.Run("cli", func(t *testing.T) {
		srv := &sshtest.Server{User: "ops", Password: "ssh-secret", Faults: sshtest.Faults{Stall: sshtest.StallAuth}}
		cliTunnel(t, srv)
		wantFailLine(t, tunnelTest(t, "1"), 6, "TIMEOUT", "ssh-timeout", "phase=auth")
		if srv.Counts().Passwords != 1 {
			t.Errorf("counts %+v", srv.Counts())
		}
	})
}

// stallNoneReply is profile test over a bastion that never answers the
// first userauth request: a handshake-phase timeout, no auth line.
func stallNoneReply(t *testing.T) *sshtest.Server {
	srv := &sshtest.Server{User: "ops", Password: "ssh-secret", Faults: sshtest.Faults{Stall: sshtest.StallNoneReply}}
	cliTunnel(t, srv)
	r := tunnelTest(t, "1")
	wantFailLine(t, r, 6, "TIMEOUT", "ssh-timeout", "phase=handshake")
	if strings.Contains(r.stderr, " phase=auth ") {
		t.Errorf("an auth line:\n%s", r.stderr)
	}
	return srv
}

func TestSSHStallBeforeFirstAuthCallback(t *testing.T) {
	t.Run("cli", func(t *testing.T) {
		// The host key was checked: the request after it stalls.
		if srv := stallNoneReply(t); !srv.Counts().AuthRequested {
			t.Errorf("counts %+v", srv.Counts())
		}
	})
}

func TestSSHStallAwaitingNoneReply(t *testing.T) {
	t.Run("cli", func(t *testing.T) { stallNoneReply(t) })
}

func TestSSHNoneReplyEOFIsHandshakeFailure(t *testing.T) {
	t.Run("cli", func(t *testing.T) {
		cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret", Faults: sshtest.Faults{CloseAtAuth: true}})
		r := tunnelTest(t, "5")
		wantFailLine(t, r, 3, "CONNECTION_FAILED", "ssh-handshake-failed", "phase=handshake")
		if strings.Contains(r.stderr, " phase=auth ") {
			t.Errorf("an auth line:\n%s", r.stderr)
		}
	})
}

func TestHostKeyMismatchHintRendering(t *testing.T) {
	t.Run("envelope", func(t *testing.T) {
		tn := cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"})
		_, k, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		other, err := ssh.NewSignerFromKey(k)
		if err != nil {
			t.Fatal(err)
		}
		line := knownhosts.Line([]string{knownhosts.Normalize(tn.sshAddr)}, other.PublicKey()) + "\n"
		if err := os.WriteFile(tn.store, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		r := tunnelTest(t, "5")
		wantSSHError(t, r, 3, "CONNECTION_FAILED", "ssh-host-key-mismatch", "ssh-keygen -R ", tn.store)
	})
}

func TestPooledDialTimeoutClassification(t *testing.T) {
	// j: the startup handed off never answers; the deadline after the
	// handoff is a PostgreSQL timeout, traced on the channel's pg line.
	t.Run("cli", func(t *testing.T) {
		stub := &sshtest.PGStub{Script: sshtest.PGNeverAnswer}
		t.Cleanup(stub.Close)
		cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"}, func(tn *tunnel) {
			tn.serve = stub.Serve
			tn.conn = func(c *config.Connection) { c.SSLMode = "disable" }
		})
		wantFailLine(t, tunnelTest(t, "1"), 6, "TIMEOUT", "", "phase=pg", "reason=pg-other")
	})
	// h: A refused TLS, B's open rejected after the deadline: B timed out,
	// its rejection late.
	t.Run("h_cli", func(t *testing.T) {
		stub := &sshtest.PGStub{}
		t.Cleanup(stub.Close)
		cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret", Faults: sshtest.Faults{LateReject: 1500 * time.Millisecond}},
			func(tn *tunnel) { tn.serve = stub.Serve })
		var stdout bytes.Buffer
		stderr := &lockedBuffer{}
		h := &sshHarness{}
		exit := run(context.Background(), newCommandTree(h.deps()),
			[]string{"profile", "test", "tun", "-o", "json", "--connect-timeout", "1", "--verbose"}, Env{Stdout: &stdout, Stderr: stderr})
		r := runResult{exit, stdout.String(), stderr.String()}
		wantFailLine(t, r, 6, "TIMEOUT", "ssh-timeout", "phase=channel")
		ids := traceIDs(r.stderr, "channel")
		if e := firstError(t, envelope(t, r.stdout)); len(ids) != 2 || e["attemptId"] != ids[1] {
			t.Fatalf("reported %v, channels %v", e["attemptId"], ids)
		}
		// B's open, settled after the commit, is counted late on its cleanup line.
		cleanup := "ssh: attempt=" + ids[1] + " phase=session result=ok"
		deadline := time.Now().Add(5 * time.Second)
		for !strings.Contains(stderr.String(), cleanup) {
			if time.Now().After(deadline) {
				t.Fatalf("no cleanup line:\n%s", stderr.String())
			}
			time.Sleep(50 * time.Millisecond)
		}
		s := stderr.String()
		if l := s[strings.Index(s, cleanup):]; !strings.Contains(l[:strings.IndexByte(l, '\n')], " late=") {
			t.Errorf("B's cleanup line counts no late candidate:\n%s", s)
		}
	})
}

func TestTLSOnlyFailureReportsHandedOffChannel(t *testing.T) {
	t.Run("cli", func(t *testing.T) {
		cfg, _, err := sshtest.SelfSignedTLS()
		if err != nil {
			t.Fatal(err)
		}
		stub := &sshtest.PGStub{TLS: cfg}
		t.Cleanup(stub.Close)
		cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"}, func(tn *tunnel) {
			tn.serve = stub.Serve
			tn.conn = func(c *config.Connection) { c.SSLMode = "verify-full" }
		})
		r := tunnelTest(t, "5")
		wantFailLine(t, r, 3, "CONNECTION_FAILED", "", "phase=pg", "reason=pg-tls")
		if ids := traceIDs(r.stderr, "channel"); len(ids) == 0 || firstError(t, envelope(t, r.stdout))["attemptId"] != ids[len(ids)-1] {
			t.Errorf("channels %v", ids)
		}
		if n := len(stub.Startups()); n != 0 {
			t.Errorf("%d StartupMessages before the TLS failure", n)
		}
	})
}

func TestPGStartupFailureAfterMultipleChannelAttempts(t *testing.T) {
	t.Run("cli", func(t *testing.T) {
		stub := &sshtest.PGStub{Script: sshtest.PGFail}
		t.Cleanup(stub.Close)
		cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"}, func(tn *tunnel) { tn.serve = stub.Serve })
		r := tunnelTest(t, "5")
		wantFailLine(t, r, 4, "AUTH_FAILED", "", "phase=pg", "reason=pg-auth")
		ids := traceIDs(r.stderr, "channel")
		if len(ids) != 2 || firstError(t, envelope(t, r.stdout))["attemptId"] != ids[1] {
			t.Fatalf("channels %v", ids)
		}
		if !strings.Contains(r.stderr, "ssh: attempt="+ids[0]+" phase=pg result=fail") || !strings.Contains(r.stderr, "reason=pg-other") {
			t.Errorf("the first channel's line:\n%s", r.stderr)
		}
	})
}

// lockedBuffer is a bytes.Buffer a trace may write to after the run.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// canary is a server's or bastion's own text: on an SSH route it reaches
// neither stream (D158).
const canary = sshtest.Canary

// noCanary is the canary nowhere in texts.
func noCanary(t *testing.T, texts ...string) {
	t.Helper()
	if all := strings.Join(texts, "\n"); strings.Contains(all, canary) {
		t.Errorf("the canary reached the output:\n%s", all)
	}
}

// The bastion's own words — its banner and a channel refusal's message —
// reach neither stream.
func TestSSHErrorRenderingBoundary(t *testing.T) {
	t.Run("cli", func(t *testing.T) {
		cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret",
			Faults: sshtest.Faults{Reject: ssh.Prohibited, RejectMessage: "refused " + canary, Banner: "banner " + canary}})
		r := tunnelTest(t, "5")
		wantFailLine(t, r, 3, "CONNECTION_FAILED", "ssh-forwarding-refused")
		noCanary(t, r.stdout, r.stderr)
		r = (&sshHarness{}).run(t, "server", "info", "-p", "tun", "--connect-timeout", "5")
		if !strings.Contains(r.stdout, "ssh-forwarding-refused") {
			t.Errorf("text output:\n%s", r.stdout)
		}
		noCanary(t, r.stdout, r.stderr)
	})
}

// The envelope's attemptId, the text output's and the stderr line's are
// the last channel attempt's.
func TestSSHChannelAttemptIDMatches(t *testing.T) {
	t.Run("cli", func(t *testing.T) {
		stub := &sshtest.PGStub{Script: sshtest.PGFail}
		t.Cleanup(stub.Close)
		cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"}, func(tn *tunnel) { tn.serve = stub.Serve })
		r := tunnelTest(t, "5")
		ids := traceIDs(r.stderr, "channel")
		if len(ids) == 0 || firstError(t, envelope(t, r.stdout))["attemptId"] != ids[len(ids)-1] {
			t.Fatalf("channels %v:\n%s", ids, r.stdout)
		}
		r = (&sshHarness{}).run(t, "profile", "test", "tun", "--connect-timeout", "5", "--verbose")
		ids = traceIDs(r.stderr, "channel")
		if len(ids) == 0 || !strings.Contains(r.stdout, ids[len(ids)-1]) {
			t.Errorf("text output:\n%s\nstderr:\n%s", r.stdout, r.stderr)
		}
	})
}

func TestCLIVerboseTraceAndAttemptID(t *testing.T) {
	stub := &sshtest.PGStub{Script: sshtest.PGFail}
	t.Cleanup(stub.Close)
	cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"}, func(tn *tunnel) { tn.serve = stub.Serve })
	h := &sshHarness{}
	r := h.run(t, "profile", "test", "tun", "-o", "json", "--connect-timeout", "5")
	if id, _ := firstError(t, envelope(t, r.stdout))["attemptId"].(string); id == "" || strings.Contains(r.stderr, "ssh: attempt=") {
		t.Errorf("attemptId %q, a trace without --verbose:\n%s", id, r.stderr)
	}
	wantFailLine(t, tunnelTest(t, "5"), 4, "AUTH_FAILED", "", "phase=pg")
	// A refusal before any attempt has no id and no trace.
	r = h.run(t, "server", "info", "-p", "tun", "--port", "5", "-o", "json", "--verbose")
	if e := firstError(t, envelope(t, r.stdout)); r.exit != 2 || e["attemptId"] != nil || strings.Contains(r.stderr, "ssh: attempt=") {
		t.Errorf("exit %d, %v:\n%s", r.exit, e, r.stderr)
	}
}
