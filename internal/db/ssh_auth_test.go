package db

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/pem"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db/sshtest"
)

// authResult is one sshHandshake run: the committed error and the trace.
type authResult struct {
	err   *SSHError
	conn  ssh.Conn
	lines []string
}

// phaseLines are the result lines of phase p.
func (r authResult) phaseLines(p SSHPhase) []string {
	var out []string
	for _, l := range r.lines {
		if strings.Contains(l, " phase="+string(p)+" ") {
			out = append(out, l)
		}
	}
	return out
}

// failLine is the one fail line, with its fields.
func (r authResult) failLine(t *testing.T) string {
	t.Helper()
	var out []string
	for _, l := range r.lines {
		if strings.Contains(l, " result=fail ") {
			out = append(out, l)
		}
	}
	if len(out) != 1 {
		t.Fatalf("fail lines = %q, want one", out)
	}
	return out[0]
}

// expect checks the committed reason and phase.
func (r authResult) expect(t *testing.T, reason string, phase SSHPhase) {
	t.Helper()
	if r.err == nil || r.err.Reason != reason || r.err.Phase != phase {
		t.Fatalf("err = %+v, want %s in %s; trace:\n%s", r.err, reason, phase, strings.Join(r.lines, "\n"))
	}
}

func startSSH(t *testing.T, s *sshtest.Server) string {
	t.Helper()
	addr, err := s.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return addr
}

// runHandshake runs sshHandshake to addr within budget, ctx canceled
// after cancelAfter when non-zero, and commits its outcome.
func runHandshake(t *testing.T, addr string, creds *sshCredentials, hostKey ssh.HostKeyCallback, algos []string, budget, cancelAfter time.Duration) authResult {
	t.Helper()
	var mu sync.Mutex
	var lines []string
	rec := newAttemptRecorder("connect", func(l string) { mu.Lock(); lines = append(lines, l); mu.Unlock() })
	a := rec.start("connect", nil)
	if hostKey == nil {
		hostKey = ssh.InsecureIgnoreHostKey()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if cancelAfter > 0 {
		time.AfterFunc(cancelAfter, cancel)
	}
	deadline := time.Now().Add(budget)
	conn, _, _, err := sshHandshake(ctx, a, addr, "u", creds, hostKey, algos, deadline)
	if conn != nil {
		t.Cleanup(func() { conn.Close() })
		a.done()
	}
	fe := rec.commit(err, deadline)
	mu.Lock()
	defer mu.Unlock()
	return authResult{fe, conn, slices.Clone(lines)}
}

func passwordCreds(pw string, reads *atomic.Int32) *sshCredentials {
	return &sshCredentials{method: config.SSHAuthPassword, password: func() []byte {
		if reads != nil {
			reads.Add(1)
		}
		return []byte(pw)
	}}
}

func signerCreds(ss ...ssh.Signer) *sshCredentials {
	return &sshCredentials{method: config.SSHAuthKey, signers: func() ([]ssh.Signer, error) { return ss, nil }}
}

// authKeyFile writes k, encrypted with pass when non-nil, as a private
// key file named name.
func authKeyFile(t *testing.T, name string, k crypto.PrivateKey, pass []byte) string {
	t.Helper()
	var block *pem.Block
	var err error
	if pass == nil {
		block, err = ssh.MarshalPrivateKey(k, "")
	} else {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(k, "", pass)
	}
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func newEd25519(t *testing.T) (ed25519.PrivateKey, ssh.Signer) {
	t.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return k, s
}

func newRSA(t *testing.T) (*rsa.PrivateKey, ssh.Signer) {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return k, s
}

func hasField(line, kv string) bool { return slices.Contains(strings.Fields(line), kv) }

const authBudget = 10 * time.Second

func TestSSHAuthMethods(t *testing.T) {
	t.Run("keyfile", func(t *testing.T) {
		k, s := newEd25519(t)
		srv := &sshtest.Server{User: "u", AuthorizedKeys: []ssh.PublicKey{s.PublicKey()}}
		creds, err := resolveSSHCredentials(&config.SSHSettings{Auth: config.SSHAuthKey, KeyFile: authKeyFile(t, "id", k, nil)}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		r := runHandshake(t, startSSH(t, srv), creds, nil, nil, authBudget, 0)
		if r.err != nil || r.conn == nil || srv.Counts().Verified != 1 {
			t.Fatalf("err = %v, counts %+v", r.err, srv.Counts())
		}
		if l := r.phaseLines(SSHPhaseAuth); len(l) != 1 || !hasField(l[0], "result=ok") || !hasField(l[0], "methods=publickey") || !hasField(l[0], "offered="+ssh.FingerprintSHA256(s.PublicKey())) {
			t.Fatalf("auth lines = %q", l)
		}
	})
	t.Run("password", func(t *testing.T) {
		srv := &sshtest.Server{User: "u", Password: "pw"}
		r := runHandshake(t, startSSH(t, srv), passwordCreds("pw", nil), nil, nil, authBudget, 0)
		if r.err != nil || r.conn == nil || srv.Counts().Passwords != 1 {
			t.Fatalf("err = %v, counts %+v", r.err, srv.Counts())
		}
	})
	t.Run("agent", func(t *testing.T) {
		k, s := newEd25519(t)
		ag := &sshtest.Agent{Keys: []agent.AddedKey{{PrivateKey: k}}}
		sock, err := ag.Start()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(ag.Close)
		srv := &sshtest.Server{User: "u", AuthorizedKeys: []ssh.PublicKey{s.PublicKey()}}
		r := runHandshake(t, startSSH(t, srv), agentCredentials(sock), nil, nil, authBudget, 0)
		if r.err != nil || r.conn == nil || ag.Dials() != 1 {
			t.Fatalf("err = %v, agent dials %d", r.err, ag.Dials())
		}
		if l := r.phaseLines(SSHPhaseAuth); len(l) != 1 || !hasField(l[0], "agent_keys=1") {
			t.Fatalf("auth lines = %q", l)
		}
	})
	t.Run("wrong_password", func(t *testing.T) {
		srv := &sshtest.Server{User: "u", Password: "pw"}
		r := runHandshake(t, startSSH(t, srv), passwordCreds("nope", nil), nil, nil, authBudget, 0)
		r.expect(t, ReasonAuthFailed, SSHPhaseAuth)
		if l := r.failLine(t); !hasField(l, "outcome=exhausted") || !hasField(l, "methods=password") {
			t.Fatalf("fail line = %q", l)
		}
		if c := srv.Counts(); c.Opens != 0 || c.PGDials != 0 {
			t.Fatalf("counts %+v", c)
		}
	})
	t.Run("unknown_key", func(t *testing.T) {
		_, s := newEd25519(t)
		_, other := newEd25519(t)
		var sigs sshtest.Signatures
		srv := &sshtest.Server{User: "u", AuthorizedKeys: []ssh.PublicKey{other.PublicKey()}}
		r := runHandshake(t, startSSH(t, srv), signerCreds(sigs.Signer(s)), nil, nil, authBudget, 0)
		r.expect(t, ReasonAuthFailed, SSHPhaseAuth)
		if sigs.Count() != 0 || srv.Counts().Verified != 0 {
			t.Fatalf("signatures %d, counts %+v", sigs.Count(), srv.Counts())
		}
	})
}

// kiServer offers only keyboard-interactive, answering with ask.
func kiServer(ask func(ssh.KeyboardInteractiveChallenge) error) *sshtest.Server {
	return &sshtest.Server{User: "u", KeyboardInteractive: ask}
}

// askPassword is one round with one hidden prompt, which must be pw.
func askPassword(pw string) func(ssh.KeyboardInteractiveChallenge) error {
	return func(ask ssh.KeyboardInteractiveChallenge) error {
		a, err := ask("", "", []string{"Password: "}, []bool{false})
		if err != nil || len(a) != 1 || a[0] != pw {
			return errors.New("wrong")
		}
		return nil
	}
}

func TestPasswordKeyboardInteractiveSinglePrompt(t *testing.T) {
	srv := kiServer(askPassword("pw"))
	r := runHandshake(t, startSSH(t, srv), passwordCreds("pw", nil), nil, nil, authBudget, 0)
	if r.err != nil || r.conn == nil || srv.Counts().KIResponses != 1 {
		t.Fatalf("err = %v, counts %+v", r.err, srv.Counts())
	}
	if l := r.phaseLines(SSHPhaseAuth); len(l) != 1 || !hasField(l[0], "ki_prompts=1") || !hasField(l[0], "ki_echo=0") || !hasField(l[0], "methods=keyboard-interactive") {
		t.Fatalf("auth lines = %q", l)
	}
}

func TestKeyboardInteractiveOtherChallengesRefused(t *testing.T) {
	for _, c := range []struct {
		name    string
		ask     func(ssh.KeyboardInteractiveChallenge) error
		answers int
	}{
		{"echoed", func(ask ssh.KeyboardInteractiveChallenge) error {
			_, err := ask("", "", []string{"Code: "}, []bool{true})
			return err
		}, 0},
		{"two_prompts", func(ask ssh.KeyboardInteractiveChallenge) error {
			_, err := ask("", "", []string{"Password: ", "OTP: "}, []bool{false, false})
			return err
		}, 0},
		{"second_round", func(ask ssh.KeyboardInteractiveChallenge) error {
			if err := askPassword("pw")(ask); err != nil {
				return err
			}
			_, err := ask("", "", []string{"Password: "}, []bool{false})
			return err
		}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			var reads atomic.Int32
			srv := kiServer(c.ask)
			r := runHandshake(t, startSSH(t, srv), passwordCreds("pw", &reads), nil, nil, authBudget, 0)
			r.expect(t, ReasonAuthUnsupported, SSHPhaseAuth)
			if n := srv.Counts().KIResponses; n != c.answers || int(reads.Load()) != c.answers {
				t.Fatalf("answers %d, secret reads %d, want %d", n, reads.Load(), c.answers)
			}
		})
	}
}

func TestKeyboardInteractiveRefusalIsTerminal(t *testing.T) {
	t.Run("core", func(t *testing.T) {
		srv := kiServer(func(ask ssh.KeyboardInteractiveChallenge) error {
			_, err := ask("", "", []string{"Code: "}, []bool{true})
			return err
		})
		r := runHandshake(t, startSSH(t, srv), passwordCreds("pw", nil), nil, nil, authBudget, 0)
		r.expect(t, ReasonAuthUnsupported, SSHPhaseAuth)
		if l := r.failLine(t); !hasField(l, "outcome=unsupported") || !hasField(l, "methods=keyboard-interactive") || !hasField(l, "ki_echo=1") {
			t.Fatalf("fail line = %q", l)
		}
		if c := srv.Counts(); c.KIExchanges != 1 {
			t.Fatalf("counts %+v, want one exchange", c)
		}
	})
}

func TestPPKKeyRefusedWithHint(t *testing.T) {
	k, _ := newEd25519(t)
	for _, name := range []string{"id.ppk", "ID.PPK"} {
		t.Run(name, func(t *testing.T) {
			path := authKeyFile(t, name, k, nil)
			_, err := resolveSSHCredentials(&config.SSHSettings{Auth: config.SSHAuthKey, KeyFile: path}, nil, nil)
			if reasonOf(err) != ReasonUnsupported || !strings.Contains(asSSH(t, err).publish(nil).Error(), "convert with: puttygen key.ppk -O private-openssh -o key") {
				t.Fatalf("err = %v (%v)", err, SSHCause(err))
			}
		})
	}
	// Refused by name, before any read.
	_, err := resolveSSHCredentials(&config.SSHSettings{Auth: config.SSHAuthKey, KeyFile: filepath.Join(t.TempDir(), "absent.ppk")}, nil, nil)
	if reasonOf(err) != ReasonUnsupported || !strings.Contains(asSSH(t, err).publish(nil).Error(), "puttygen") {
		t.Fatalf("absent: err = %v (%v)", err, SSHCause(err))
	}
	// A key-file policy refusal renders its rule, never the path.
	absent := filepath.Join(t.TempDir(), "absent")
	_, err = resolveSSHCredentials(&config.SSHSettings{Auth: config.SSHAuthKey, KeyFile: absent}, nil, nil)
	if msg := asSSH(t, err).publish(nil).Error(); !strings.HasSuffix(msg, ". Key file does not exist") || strings.Contains(msg, absent) {
		t.Fatalf("policy: err = %q", msg)
	}
	// Both hints reach Connect's caller.
	f := newTunnelFixture(t)
	for file, want := range map[string]string{authKeyFile(t, "id.ppk", k, nil): "puttygen", absent: "Key file does not exist"} {
		f.conn.SSH.KeyFile = file
		if _, err := Connect(t.Context(), f.conn, RoleQuery); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Connect: %v, want %q", err, want)
		}
	}
}

// stockServer serves cfg once on a loopback port.
func stockServer(t *testing.T, cfg *ssh.ServerConfig) string {
	t.Helper()
	_, hk := newEd25519(t)
	cfg.AddHostKey(hk)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { ln.Close(); <-done })
	go func() {
		defer close(done)
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		if sc, chans, reqs, err := ssh.NewServerConn(c, cfg); err == nil {
			go ssh.DiscardRequests(reqs)
			go func() {
				for nc := range chans {
					nc.Reject(ssh.Prohibited, "")
				}
			}()
			sc.Wait()
		}
	}()
	return ln.Addr().String()
}

func TestSSHSignerWrapperKeepsInterfaces(t *testing.T) {
	k, s := newRSA(t)
	// rsaServer accepts s with rsa-sha2-* only and reports the algorithm.
	rsaServer := func(t *testing.T) (string, *atomic.Value) {
		var alg atomic.Value
		cfg := &ssh.ServerConfig{
			PublicKeyAuthAlgorithms: []string{ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSASHA512},
			PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
				if string(key.Marshal()) != string(s.PublicKey().Marshal()) {
					return nil, errors.New("no")
				}
				return &ssh.Permissions{}, nil
			},
			VerifiedPublicKeyCallback: func(_ ssh.ConnMetadata, _ ssh.PublicKey, p *ssh.Permissions, a string) (*ssh.Permissions, error) {
				alg.Store(a)
				return p, nil
			},
		}
		return stockServer(t, cfg), &alg
	}
	t.Run("agent", func(t *testing.T) {
		ag := &sshtest.Agent{Keys: []agent.AddedKey{{PrivateKey: k}}}
		sock, err := ag.Start()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(ag.Close)
		addr, alg := rsaServer(t)
		r := runHandshake(t, addr, agentCredentials(sock), nil, nil, authBudget, 0)
		if r.err != nil {
			t.Fatalf("err = %v; trace:\n%s", r.err, strings.Join(r.lines, "\n"))
		}
		if a, _ := alg.Load().(string); a != ssh.KeyAlgoRSASHA256 && a != ssh.KeyAlgoRSASHA512 {
			t.Fatalf("algorithm %q", a)
		}
	})
	t.Run("keyfile", func(t *testing.T) {
		creds, err := resolveSSHCredentials(&config.SSHSettings{Auth: config.SSHAuthKey, KeyFile: authKeyFile(t, "id_rsa", k, nil)}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		ss, err := creds.signers()
		if err != nil || len(ss) != 1 {
			t.Fatal(ss, err)
		}
		// Only rsa-sha2-512: the wrapper must forward Algorithms, or
		// x/crypto picks rsa-sha2-256, the key format's first.
		m, err := ssh.NewSignerWithAlgorithms(ss[0].(ssh.AlgorithmSigner), []string{ssh.KeyAlgoRSASHA512})
		if err != nil {
			t.Fatal(err)
		}
		addr, alg := rsaServer(t)
		r := runHandshake(t, addr, signerCreds(m), nil, nil, authBudget, 0)
		if r.err != nil {
			t.Fatalf("err = %v; trace:\n%s", r.err, strings.Join(r.lines, "\n"))
		}
		if a, _ := alg.Load().(string); a != ssh.KeyAlgoRSASHA512 {
			t.Fatalf("algorithm %q", a)
		}
	})
}

// latchOnSelect makes the next handshake latch a cancel as AuthCallback
// returns a method, before its credential callback runs.
func latchOnSelect(t *testing.T) {
	sshAuthSelected = func(_ string, latch func()) { latch() }
	t.Cleanup(func() { sshAuthSelected = nil })
}

func TestSSHLatchBeforeCredentialCallback(t *testing.T) {
	t.Run("password", func(t *testing.T) {
		latchOnSelect(t)
		var reads atomic.Int32
		srv := &sshtest.Server{User: "u", Password: "pw"}
		r := runHandshake(t, startSSH(t, srv), passwordCreds("pw", &reads), nil, nil, authBudget, 0)
		r.expect(t, ReasonCanceled, SSHPhaseAuth)
		if reads.Load() != 0 || srv.Counts().Passwords != 0 {
			t.Fatalf("secret reads %d, counts %+v", reads.Load(), srv.Counts())
		}
	})
	t.Run("keyboard_interactive", func(t *testing.T) {
		latchOnSelect(t)
		var reads atomic.Int32
		srv := kiServer(askPassword("pw"))
		r := runHandshake(t, startSSH(t, srv), passwordCreds("pw", &reads), nil, nil, authBudget, 0)
		r.expect(t, ReasonCanceled, SSHPhaseAuth)
		if reads.Load() != 0 || srv.Counts().KIResponses != 0 {
			t.Fatalf("secret reads %d, counts %+v", reads.Load(), srv.Counts())
		}
	})
	t.Run("deadline", func(t *testing.T) {
		// A deadline passed with nothing latched yet is the latch.
		var reads atomic.Int32
		st, _, _, _ := authUnit(passwordCreds("pw", &reads))
		st.deadline = time.Now()
		if _, err := st.password(); !errors.Is(err, errSSHLatched) || reads.Load() != 0 || !isSSHDeadline(st.latched()) {
			t.Fatalf("password after the deadline: %v, %d reads", err, reads.Load())
		}
	})
	t.Run("signer", func(t *testing.T) {
		// Latched between the probe and the signature.
		var latch atomic.Value
		sshAuthSelected = func(_ string, l func()) { latch.Store(l) }
		t.Cleanup(func() { sshAuthSelected = nil })
		_, s := newEd25519(t)
		var sigs sshtest.Signatures
		var verified atomic.Int32
		cfg := &ssh.ServerConfig{
			PublicKeyCallback: func(_ ssh.ConnMetadata, _ ssh.PublicKey) (*ssh.Permissions, error) {
				latch.Load().(func())()
				return &ssh.Permissions{}, nil
			},
			VerifiedPublicKeyCallback: func(_ ssh.ConnMetadata, _ ssh.PublicKey, p *ssh.Permissions, _ string) (*ssh.Permissions, error) {
				verified.Add(1)
				return p, nil
			},
		}
		r := runHandshake(t, stockServer(t, cfg), signerCreds(sigs.Signer(s)), nil, nil, authBudget, 0)
		r.expect(t, ReasonCanceled, SSHPhaseAuth)
		if sigs.Count() != 0 || verified.Load() != 0 {
			t.Fatalf("signatures %d, verified %d", sigs.Count(), verified.Load())
		}
	})
}

// authUnit is an auth state on an attempt in phase handshake, and its
// recorder.
func authUnit(creds *sshCredentials) (*sshAuthState, *sshAttempt, *AttemptRecorder, *[]string) {
	var lines []string
	rec := newAttemptRecorder("connect", func(l string) { lines = append(lines, l) })
	a := rec.start("connect", nil)
	a.enter(SSHPhaseHandshake)
	return newSSHAuthState(a, creds, time.Now().Add(authBudget)), a, rec, &lines
}

func TestSSHNoneEmptyMethodsIsAuthFailure(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		st, _, rec, _ := authUnit(passwordCreds("pw", nil))
		m, err := st.next(&ssh.ClientAuthContext{AllowedMethods: []string{}, TriedMethods: []string{"none"}})
		if m != nil || reasonOf(err) != ReasonAuthFailed {
			t.Fatalf("next = %v, %v", m, err)
		}
		fe := rec.commit(err, time.Time{})
		if fe.Phase != SSHPhaseAuth || !slices.Contains(fe.Fields, SSHField{"outcome", "exhausted"}) {
			t.Fatalf("final %+v", fe)
		}
	})
	t.Run("nil", func(t *testing.T) {
		st, a, _, _ := authUnit(passwordCreds("pw", nil))
		m, err := st.next(&ssh.ClientAuthContext{TriedMethods: []string{"none"}})
		if m != nil || err != nil || a.phase != SSHPhaseHandshake {
			t.Fatalf("next = %v, %v; phase %s", m, err, a.phase)
		}
	})
}

func TestSSHNoneAuthRefused(t *testing.T) {
	for _, c := range []struct {
		name string
		srv  *sshtest.Server
	}{
		{"no_client_auth", &sshtest.Server{NoClientAuth: true}},
		{"ki_success_without_challenge", kiServer(func(ssh.KeyboardInteractiveChallenge) error { return nil })},
	} {
		t.Run(c.name, func(t *testing.T) {
			var reads atomic.Int32
			r := runHandshake(t, startSSH(t, c.srv), passwordCreds("pw", &reads), nil, nil, authBudget, 0)
			r.expect(t, ReasonAuthUnsupported, SSHPhaseAuth)
			if r.conn != nil || c.srv.Counts().Opens != 0 || reads.Load() != 0 {
				t.Fatalf("conn %v, counts %+v, reads %d", r.conn, c.srv.Counts(), reads.Load())
			}
			if l := r.phaseLines(SSHPhaseAuth); len(l) != 1 || !hasField(l[0], "result=fail") || !hasField(l[0], "outcome=none_accepted") {
				t.Fatalf("auth lines = %q", l)
			}
		})
	}
}

func TestSSHNoneReplyEOFIsHandshakeFailure(t *testing.T) {
	t.Run("core", func(t *testing.T) {
		srv := &sshtest.Server{User: "u", Password: "pw", Faults: sshtest.Faults{CloseAtAuth: true}}
		r := runHandshake(t, startSSH(t, srv), passwordCreds("pw", nil), nil, nil, authBudget, 0)
		r.expect(t, ReasonHandshakeFailed, SSHPhaseHandshake)
		if l := r.phaseLines(SSHPhaseAuth); len(l) != 0 {
			t.Fatalf("auth lines = %q", l)
		}
	})
}

func TestSSHStallAwaitingNoneReply(t *testing.T) {
	t.Run("core", func(t *testing.T) {
		for _, c := range []struct {
			name           string
			budget, cancel time.Duration
			reason         string
		}{
			{"timeout", 300 * time.Millisecond, 0, ReasonTimeout},
			{"canceled", authBudget, 300 * time.Millisecond, ReasonCanceled},
		} {
			srv := &sshtest.Server{User: "u", Password: "pw", Faults: sshtest.Faults{Stall: sshtest.StallNoneReply}}
			r := runHandshake(t, startSSH(t, srv), passwordCreds("pw", nil), nil, nil, c.budget, c.cancel)
			r.expect(t, c.reason, SSHPhaseHandshake)
			if l := r.phaseLines(SSHPhaseAuth); len(l) != 0 {
				t.Fatalf("%s: auth lines = %q", c.name, l)
			}
		}
	})
}

func TestSSHStallBeforeFirstAuthCallback(t *testing.T) {
	t.Run("core", func(t *testing.T) {
		var checked atomic.Bool
		hk := func(string, net.Addr, ssh.PublicKey) error { checked.Store(true); return nil }
		srv := &sshtest.Server{User: "u", Password: "pw", Faults: sshtest.Faults{Stall: sshtest.StallNoneReply}}
		r := runHandshake(t, startSSH(t, srv), passwordCreds("pw", nil), hk, nil, 300*time.Millisecond, 0)
		r.expect(t, ReasonTimeout, SSHPhaseHandshake)
		if !checked.Load() || !srv.Counts().AuthRequested {
			t.Fatalf("host key checked %v, counts %+v", checked.Load(), srv.Counts())
		}
	})
}

func TestSSHAuthStallTimeout(t *testing.T) {
	t.Run("core", func(t *testing.T) {
		srv := &sshtest.Server{User: "u", Password: "pw", Faults: sshtest.Faults{Stall: sshtest.StallAuth}}
		r := runHandshake(t, startSSH(t, srv), passwordCreds("pw", nil), nil, nil, 300*time.Millisecond, 0)
		r.expect(t, ReasonTimeout, SSHPhaseAuth)
		if l := r.failLine(t); !hasField(l, "outcome=timeout") || !hasField(l, "methods=password") {
			t.Fatalf("fail line = %q", l)
		}
		if srv.Counts().Passwords != 1 {
			t.Fatalf("counts %+v", srv.Counts())
		}
	})
	// A cancel is latched before the stalled I/O is interrupted: the
	// AuthCallback the interrupted read triggers sees it, never exhausted.
	t.Run("canceled", func(t *testing.T) {
		srv := &sshtest.Server{User: "u", Password: "pw", Faults: sshtest.Faults{Stall: sshtest.StallAuth}}
		r := runHandshake(t, startSSH(t, srv), passwordCreds("pw", nil), nil, nil, authBudget, 300*time.Millisecond)
		r.expect(t, ReasonCanceled, SSHPhaseAuth)
		if l := r.failLine(t); !hasField(l, "outcome=cancelled") {
			t.Fatalf("fail line = %q", l)
		}
	})
}

func TestMultiKeyHostPrefersPinnedAlgorithm(t *testing.T) {
	_, rsaHost := newRSA(t)
	_, edHost := newEd25519(t)
	srv := &sshtest.Server{HostKeys: []ssh.Signer{rsaHost, edHost}, User: "u", Password: "pw"}
	addr := startSSH(t, srv)
	host, port := splitAddr(t, addr)
	ts := newTestTrust(t)
	writeUserFile(t, ts, knownhosts.Line([]string{knownhosts.Normalize(addr)}, edHost.PublicKey())+"\n")
	ctx := context.Background()
	snap, err := ts.evaluate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if algos := pinnedHostKeyAlgorithms(snap.stores, endpointDial(host, port+1)); algos != nil {
		t.Fatalf("unpinned endpoint: %q", algos)
	}
	algos := pinnedHostKeyAlgorithms(snap.stores, endpointDial(host, port))
	if len(algos) == 0 || algos[0] != ssh.KeyAlgoED25519 {
		t.Fatalf("algorithms %q", algos)
	}
	r := runHandshake(t, addr, passwordCreds("pw", nil), ts.tracedHostKeyCallback(ctx, host, port, nil, nil), algos, authBudget, 0)
	if r.err != nil {
		t.Fatalf("err = %v; trace:\n%s", r.err, strings.Join(r.lines, "\n"))
	}
	if l := r.phaseLines(SSHPhaseHandshake); len(l) != 1 || !hasField(l[0], "hostkey_alg="+ssh.KeyAlgoED25519) {
		t.Fatalf("handshake lines = %q", l)
	}
}

func TestSSHPromptsOutsideHandshake(t *testing.T) {
	k, s := newEd25519(t)
	srv := &sshtest.Server{User: "u", Password: "pw", AuthorizedKeys: []ssh.PublicKey{s.PublicKey()}}
	addr := startSSH(t, srv)
	// An encrypted key without its passphrase: refused before any dial,
	// never asked for.
	key := &config.SSHSettings{Auth: config.SSHAuthKey, KeyFile: authKeyFile(t, "id", k, []byte("secret"))}
	if _, err := resolveSSHCredentials(key, nil, func() []byte { return nil }); reasonOf(err) != ReasonSecretMissing {
		t.Fatalf("no passphrase: err = %v", err)
	}
	if _, err := resolveSSHCredentials(&config.SSHSettings{Auth: config.SSHAuthPassword}, nil, nil); reasonOf(err) != ReasonSecretMissing {
		t.Fatalf("no password: err = %v", err)
	}
	// Nor do the method callbacks dereference an absent source.
	st, _, _, _ := authUnit(&sshCredentials{method: config.SSHAuthPassword})
	if _, err := st.password(); err == nil {
		t.Fatal("password with no source answered")
	}
	if _, err := st.challenge("", "", []string{"Password: "}, []bool{false}); err == nil {
		t.Fatal("challenge with no source answered")
	}
	creds, err := resolveSSHCredentials(key, nil, func() []byte { return []byte("secret") })
	if err != nil {
		t.Fatal(err)
	}
	// An unknown host key: refused inside the handshake, nothing asked.
	host, port := splitAddr(t, addr)
	ts := newTestTrust(t)
	r := runHandshake(t, addr, creds, ts.tracedHostKeyCallback(context.Background(), host, port, nil, nil), nil, authBudget, 0)
	r.expect(t, ReasonHostUnknown, SSHPhaseHostKey)
	if c := srv.Counts(); c.AuthRequested {
		t.Fatalf("counts %+v", c)
	}
	// The same key, pinned, connects.
	ts2 := newTestTrust(t)
	writeUserFile(t, ts2, knownhosts.Line([]string{knownhosts.Normalize(addr)}, mustHostKey(t, addr))+"\n")
	r = runHandshake(t, addr, creds, ts2.tracedHostKeyCallback(context.Background(), host, port, nil, nil), nil, authBudget, 0)
	if r.err != nil {
		t.Fatalf("pinned: err = %v", r.err)
	}
}

// TestTrustStallInHandshakeIsTrustStore: a trust read stalled past the
// handshake's deadline is the trust store's failure, not a timeout
// (FR-034).
func TestTrustStallInHandshakeIsTrustStore(t *testing.T) {
	srv := &sshtest.Server{User: "u", Password: "pw"}
	addr := startSSH(t, srv)
	host, port := splitAddr(t, addr)
	ts := newTestTrust(t)
	st := stallReads(ts, nil)
	st.stall.Store(true)
	unstallOnCleanup(t, ts, st)
	const budget = 300 * time.Millisecond
	// The read outlives the handshake's deadline: the latch fires first.
	ctx, cancel := context.WithTimeout(context.Background(), budget+200*time.Millisecond)
	defer cancel()
	r := runHandshake(t, addr, passwordCreds("pw", nil), ts.tracedHostKeyCallback(ctx, host, port, nil, nil), nil, budget, 0)
	r.expect(t, ReasonTrustStore, SSHPhaseHostKey)
}

// mustHostKey is the host key addr presents by default.
func mustHostKey(t *testing.T, addr string) ssh.PublicKey {
	t.Helper()
	var key ssh.PublicKey
	cfg := &ssh.ClientConfig{User: "probe", HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
		key = k
		return errors.New("probe done")
	}}
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ssh.NewClientConn(c, addr, cfg)
	if key == nil {
		t.Fatal("no host key")
	}
	return key
}
