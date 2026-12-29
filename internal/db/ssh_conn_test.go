package db

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/radix29/pgms/internal/config"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// silentServer accepts connections and never answers, as a hung database.
func silentServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { c.Close() })
		}
	}()
	return ln.Addr().String()
}

// within fails the test when f takes longer than d, rather than hanging it.
func within(t *testing.T, d time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not end within %v", what, d)
	}
}

func isTimeout(err error) bool {
	ne, ok := errors.AsType[net.Error](err)
	return ok && ne.Timeout()
}

// A read deadline ends a read in flight, loses nothing that arrives later,
// and cleared lets the connection go on, as pgx expects of a net.Conn.
func TestTunnelConnReadDeadline(t *testing.T) {
	b := pinned(t)
	tn := acquireTunnel(b.tunnel("pw"))
	defer tn.release()
	conn, err := tn.dial(ctxT(t), "tcp", echoServer(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	buf := make([]byte, 2)
	within(t, 5*time.Second, "a read past its deadline", func() {
		_ = conn.SetDeadline(time.Now().Add(50 * time.Millisecond))
		if _, err := conn.Read(buf); !isTimeout(err) {
			t.Errorf("Read = %v, want a timeout", err)
		}
		_ = conn.SetDeadline(time.Now()) // the write timer can fire a moment after the read's
		if _, err := conn.Write([]byte("x")); !isTimeout(err) {
			t.Errorf("Write past the deadline = %v, want a timeout", err)
		}
	})
	_ = conn.SetDeadline(time.Time{})
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"pi", "ng"} { // a chunk read in parts
		if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != want {
			t.Fatalf("read %q, %v, want %q", buf, err, want)
		}
	}
}

// A write blocked on a peer that stopped reading ends at its deadline.
func TestTunnelConnWriteDeadline(t *testing.T) {
	near, far := net.Pipe()
	defer far.Close()
	c := newTunnelConn(near, tunnelAddr("db:5432"), nil, func() {})
	defer c.Close()
	within(t, 5*time.Second, "a blocked write", func() {
		time.AfterFunc(50*time.Millisecond, func() { _ = c.SetDeadline(time.Now()) })
		if _, err := c.Write([]byte("x")); !isTimeout(err) {
			t.Errorf("Write = %v, want a timeout", err)
		}
	})
}

// A database that accepts and never answers ends the connect with its ctx,
// not never.
func TestSSHConnectToHungDatabaseEnds(t *testing.T) {
	b := pinned(t)
	host, port, _ := net.SplitHostPort(silentServer(t))
	p, _ := net.LookupPort("tcp", port)
	opts := config.Connection{Host: host, Port: p, User: "u", Database: "d", SSH: b.tunnel("pw")}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	within(t, 10*time.Second, "Connect", func() {
		if _, err := Connect(ctx, opts, RoleCLI); err == nil {
			t.Error("Connect to a silent server succeeded")
		}
	})
}

// A refused SSH password is sent on one login, though sslmode=prefer has pgx
// dial again after a failure: more can lock the account.
func TestSSHWrongPasswordTriedOnce(t *testing.T) {
	b := pinned(t)
	opts := config.Connection{Host: "db.invalid", User: "u", Database: "d", SSLMode: "prefer", SSH: b.tunnel("nope")}
	if _, err := Connect(ctxT(t), opts, RoleCLI); !errors.Is(err, ErrSSHAuth) {
		t.Fatalf("Connect = %v, want ErrSSHAuth", err)
	}
	if n := len(b.conns); n != 1 {
		t.Errorf("%d SSH logins, want 1", n)
	}
}

// An open channel outlives the ServerConn's reference, and the session ends
// with the last of them, a dial made after the release included.
func TestSSHTunnelChannelHoldsSession(t *testing.T) {
	b := pinned(t)
	target := echoServer(t)
	tn := acquireTunnel(b.tunnel("pw"))
	conn, err := tn.dial(ctxT(t), "tcp", target)
	if err != nil {
		t.Fatal(err)
	}
	tn.release()
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(conn, make([]byte, 4)); err != nil {
		t.Fatalf("read after the release: %v", err)
	}
	ended := func(done <-chan struct{}) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("the SSH session was left open")
		}
	}
	done := conn.(*tunnelConn).done
	conn.Close()
	ended(done)

	late, err := tn.dial(ctxT(t), "tcp", target)
	if err != nil {
		t.Fatal(err)
	}
	done = late.(*tunnelConn).done
	late.Close()
	ended(done)
}

// A session whose bastion stops answering is closed, so the next dial
// replaces it.
func TestSSHKeepAliveClosesSilentSession(t *testing.T) {
	signer := newBastion(t).hostKey
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	near, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	far, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		cfg := &ssh.ServerConfig{NoClientAuth: true}
		cfg.AddHostKey(signer)
		// Its requests are never answered.
		_, _, _, _ = ssh.NewServerConn(far, cfg)
	}()
	conn, chans, reqs, err := ssh.NewClientConn(near, "b:22", &ssh.ClientConfig{HostKeyCallback: ssh.InsecureIgnoreHostKey()})
	if err != nil {
		t.Fatal(err)
	}
	<-served
	c := ssh.NewClient(conn, chans, reqs)
	done, ended := make(chan struct{}), make(chan struct{})
	go func() { _ = c.Wait(); close(done) }()
	go func() { defer close(ended); keepAlive(c, done, 20*time.Millisecond, 50*time.Millisecond) }()
	within(t, 5*time.Second, "a silent session", func() { <-done; <-ended })
}

func ecdsaSigner(t *testing.T) ssh.Signer {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// certified gives b a host certificate signed by a new CA, beside its plain
// key, and returns the CA.
func certified(t *testing.T, b *bastion) ssh.Signer {
	t.Helper()
	ca := ecdsaSigner(t)
	host, _, _ := net.SplitHostPort(b.addr)
	cert := &ssh.Certificate{Key: b.hostKey.PublicKey(), CertType: ssh.HostCert,
		ValidPrincipals: []string{host, b.addr}, ValidBefore: ssh.CertTimeInfinity}
	if err := cert.SignCert(rand.Reader, ca); err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewCertSigner(cert, b.hostKey)
	if err != nil {
		t.Fatal(err)
	}
	b.extraKey.Store(&s)
	return ca
}

func writeKnownHosts(t *testing.T, line string) {
	t.Helper()
	path := config.KnownHostsPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("# comment\n"+line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// @cert-authority lines and host certificates: a certificate the CA signed
// is accepted; one no line vouches for falls back to the plain key's prompt;
// and a CA covering the host does not make its plain key a changed one.
func TestSSHHostCertificates(t *testing.T) {
	clearLibpqEnv(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	login := func(b *bastion) error {
		c, err := openSSH(ctxT(t), b.tunnel("pw"))
		if err == nil {
			c.Close()
		}
		return err
	}
	b := newBastion(t)
	ca := certified(t, b)
	if _, ok := errors.AsType[*UnknownHostKeyError](login(b)); !ok {
		t.Errorf("an unvouched certificate = %v, want the unknown-key prompt", login(b))
	}
	authority := "@cert-authority " + knownhosts.Line([]string{b.addr}, ca.PublicKey())
	writeKnownHosts(t, authority)
	if err := login(b); err != nil {
		t.Errorf("a certificate its CA signed = %v", err)
	}
	b.extraKey.Store(nil)
	err := login(b)
	if _, ok := errors.AsType[*UnknownHostKeyError](err); !ok || strings.Contains(err.Error(), "CHANGED") {
		t.Errorf("a plain key under a CA line = %v, want the unknown-key prompt", err)
	}
}

// A host certificate that a covering CA line does not vouch for (another CA
// signed it, or it is for another name) counts as its plain key, as in OpenSSH:
// accepted when known, prompted for when not, refused when changed or when the
// key or its CA is revoked.
func TestSSHUnvouchedCertificateUnderAuthority(t *testing.T) {
	b := pinned(t)
	ca := certified(t, b)
	plain := knownhosts.Line([]string{b.addr}, b.hostKey.PublicKey())
	other := "@cert-authority " + knownhosts.Line([]string{b.addr}, ecdsaSigner(t).PublicKey())
	login := func() error {
		c, err := openSSH(ctxT(t), b.tunnel("pw"))
		if err == nil {
			c.Close()
		}
		return err
	}

	writeKnownHosts(t, other+"\n"+plain)
	if err := login(); err != nil {
		t.Errorf("a known plain key = %v", err)
	}

	writeKnownHosts(t, other)
	err := login()
	unknown, ok := errors.AsType[*UnknownHostKeyError](err)
	if !ok {
		t.Fatalf("an unknown plain key = %v, want the unknown-key prompt", err)
	}
	if got, want := unknown.Fingerprint(), ssh.FingerprintSHA256(b.hostKey.PublicKey()); got != want {
		t.Errorf("the prompt shows %s, want the plain key's %s", got, want)
	}
	if err := TrustHostKey(unknown); err != nil {
		t.Fatal(err)
	}
	if err := login(); err != nil {
		t.Errorf("after pinning = %v", err)
	}

	writeKnownHosts(t, other+"\n"+knownhosts.Line([]string{b.addr}, ecdsaSigner(t).PublicKey()))
	if err := login(); err == nil || !strings.Contains(err.Error(), "CHANGED") {
		t.Errorf("a changed plain key = %v, want the changed-key refusal", err)
	}

	for what, key := range map[string]ssh.PublicKey{"host key": b.hostKey.PublicKey(), "CA": ca.PublicKey()} {
		writeKnownHosts(t, other+"\n"+plain+"\n@revoked "+knownhosts.Line([]string{"*"}, key))
		if err := login(); err == nil || !strings.Contains(err.Error(), "@revoked") {
			t.Errorf("a revoked %s = %v, want the revoked refusal", what, err)
		}
	}
}

// A known_hosts file without one line x/crypto can read (a key type it does
// not know) is passed over, as OpenSSH does, and does not block every connect.
func TestSSHKnownHostsWithoutUsableLine(t *testing.T) {
	b := pinned(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.Mkdir(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ssh", "known_hosts"), []byte("db1 ssh-future AAAA\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := openSSH(ctxT(t), b.tunnel("pw"))
	if err != nil {
		t.Fatalf("openSSH = %v", err)
	}
	c.Close()
}

// A refused password is not sent again to a keyboard-interactive prompt on
// the same login, which PAM would count as a second failure; a server that
// offers only the prompt still gets it.
func TestSSHPasswordSentOnce(t *testing.T) {
	b := pinned(t)
	var sent atomic.Int32
	check := func(pw string) (*ssh.Permissions, error) {
		sent.Add(1)
		if pw == "pw" {
			return nil, nil
		}
		return nil, errors.New("denied")
	}
	b.auth.Store(&ssh.ServerConfig{
		PasswordCallback: func(_ ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) { return check(string(pw)) },
		KeyboardInteractiveCallback: func(_ ssh.ConnMetadata, ask ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			answers, err := ask("", "", []string{"Password: "}, []bool{false})
			if err != nil {
				return nil, err
			}
			return check(answers[0])
		},
	})
	if _, err := openSSH(ctxT(t), b.tunnel("nope")); !errors.Is(err, ErrSSHAuth) {
		t.Errorf("a wrong password = %v, want ErrSSHAuth", err)
	}
	if n := sent.Load(); n != 1 {
		t.Errorf("the refused password was sent %d times, want 1", n)
	}

	b.auth.Store(&ssh.ServerConfig{KeyboardInteractiveCallback: b.auth.Load().KeyboardInteractiveCallback})
	c, err := openSSH(ctxT(t), b.tunnel("pw"))
	if err != nil {
		t.Fatalf("keyboard-interactive alone = %v", err)
	}
	c.Close()
}

// An agent that does not answer (a confirmation nobody gives) does not hold
// the login past its ctx: Cancel would leave the tunnel busy.
func TestSSHSilentAgentEndsWithContext(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no SSH agent on Windows")
	}
	b := pinned(t)
	b.auth.Store(&ssh.ServerConfig{PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
		return nil, errors.New("denied")
	}})
	sock := filepath.Join(t.TempDir(), "agent")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		if c, err := ln.Accept(); err == nil {
			_, _ = io.Copy(io.Discard, c)
			c.Close()
		}
	}()
	t.Setenv("SSH_AUTH_SOCK", sock)
	route := b.tunnel("")
	route.Auth = config.SSHAuthAgent
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	within(t, 5*time.Second, "a login waiting for the agent", func() {
		if _, err := openSSH(ctx, route); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("openSSH = %v, want the deadline", err)
		}
	})
}

// Host names match known_hosts whatever their case, as OpenSSH lowercases
// them: otherwise a changed key reads as an unknown one, to be trusted.
func TestSSHHostCaseMatchesKnownHosts(t *testing.T) {
	clearLibpqEnv(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	b := newBastion(t)
	_, port, _ := net.SplitHostPort(b.addr)
	writeKnownHosts(t, knownhosts.Line([]string{knownhosts.Normalize("localhost:" + port)}, ecdsaSigner(t).PublicKey()))
	b.extraKey.Store(new(ecdsaSigner(t)))
	route := b.tunnel("pw")
	route.Host = "LocalHost"
	if _, err := openSSH(ctxT(t), route); err == nil || !strings.Contains(err.Error(), "CHANGED") {
		t.Errorf("openSSH = %v, want the changed-key refusal", err)
	}
}

// A pin goes on a line of its own after a file with no final line break.
func TestTrustHostKeyAfterUnterminatedLine(t *testing.T) {
	clearLibpqEnv(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	b := newBastion(t)
	path := config.KnownHostsPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	line := knownhosts.Line([]string{"other"}, ecdsaSigner(t).PublicKey())
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := TrustHostKey(&UnknownHostKeyError{Address: b.addr, Key: b.hostKey.PublicKey()}); err != nil {
		t.Fatal(err)
	}
	c, err := openSSH(ctxT(t), b.tunnel("pw"))
	if err != nil {
		t.Fatalf("after pinning: %v", err)
	}
	c.Close()
}

// A dial that begins as the last reference ends keeps the session it got.
func TestSSHDialDuringLastRelease(t *testing.T) {
	b := pinned(t)
	target := echoServer(t)
	for range 150 {
		tn := acquireTunnel(b.tunnel("pw"))
		if _, _, err := tn.session(ctxT(t)); err != nil {
			t.Fatal(err)
		}
		released := make(chan struct{})
		go func() { defer close(released); tn.release() }()
		echoThrough(t, tn, target)
		<-released
		for len(b.conns) > 0 { // one login, or two when the release came first
			<-b.conns
		}
	}
}

// A server that replaced its host key with one of another type is reported
// as changed, with what to do, not as sharing no algorithm.
func TestSSHChangedHostKeyType(t *testing.T) {
	b := pinned(t)
	writeKnownHosts(t, knownhosts.Line([]string{b.addr}, ecdsaSigner(t).PublicKey()))
	_, err := openSSH(ctxT(t), b.tunnel("pw"))
	if err == nil || !strings.Contains(err.Error(), "CHANGED") || !strings.Contains(err.Error(), "ssh-keygen -R") {
		t.Errorf("openSSH = %v, want the changed-key refusal", err)
	}
}

// Once the bastion refuses the password, the pool's later dials (a monitor's
// every refresh, sslmode=prefer's second try) do not send it again; a new
// connect does.
func TestSSHRefusedPasswordNotResentByDials(t *testing.T) {
	b := pinned(t)
	target := echoServer(t)
	tn := acquireTunnel(b.tunnel("pw"))
	defer tn.release()
	echoThrough(t, tn, target)

	var sent atomic.Int32
	var accept atomic.Bool
	b.auth.Store(&ssh.ServerConfig{PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) {
		sent.Add(1)
		if accept.Load() {
			return nil, nil
		}
		return nil, errors.New("denied")
	}})
	b.dropAll()
	<-tn.done
	for range 3 {
		if _, err := tn.dial(ctxT(t), "tcp", target); !errors.Is(err, ErrSSHAuth) {
			t.Fatalf("dial = %v, want ErrSSHAuth", err)
		}
	}
	if n := sent.Load(); n != 1 {
		t.Errorf("the refused password was sent %d times, want 1", n)
	}
	accept.Store(true)
	if err := tn.signIn(ctxT(t)); err != nil {
		t.Fatalf("a new connect = %v", err)
	}
	echoThrough(t, tn, target)
}

// A server that answers a refused password by disconnecting (OpenSSH at its
// MaxAuthTries) refused it all the same: the later dials do not send it again.
func TestSSHPasswordRefusedByDisconnect(t *testing.T) {
	b := pinned(t)
	var sent atomic.Int32
	b.auth.Store(&ssh.ServerConfig{MaxAuthTries: 1, PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) {
		sent.Add(1)
		return nil, errors.New("denied")
	}})
	tn := acquireTunnel(b.tunnel("nope"))
	defer tn.release()
	for range 3 {
		if _, err := tn.dial(ctxT(t), "tcp", "db:5432"); !errors.Is(err, ErrSSHAuth) {
			t.Errorf("dial = %v, want ErrSSHAuth", err)
		}
	}
	if n := sent.Load(); n != 1 {
		t.Errorf("the refused password was sent %d times, want 1", n)
	}
}

// A new connect that ends before the bastion answers (no network, a
// cancel) says nothing about the password: the refusal stands for the other dials.
func TestSSHRefusalOutlivesFailedSignIn(t *testing.T) {
	b := pinned(t)
	var sent atomic.Int32
	b.auth.Store(&ssh.ServerConfig{PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) {
		sent.Add(1)
		return nil, errors.New("denied")
	}})
	tn := acquireTunnel(b.tunnel("nope"))
	defer tn.release()
	if err := tn.signIn(ctxT(t)); !errors.Is(err, ErrSSHAuth) {
		t.Fatalf("signIn = %v, want ErrSSHAuth", err)
	}
	route := tn.key
	tn.key.Port = 1 // nothing listens
	if err := tn.signIn(ctxT(t)); err == nil || errors.Is(err, ErrSSHAuth) {
		t.Fatalf("signIn with no bastion = %v, want a dial error", err)
	}
	tn.key = route
	if _, err := tn.dial(ctxT(t), "tcp", "db:5432"); !errors.Is(err, ErrSSHAuth) {
		t.Errorf("dial = %v, want the refusal", err)
	}
	if n := sent.Load(); n != 1 {
		t.Errorf("the refused password was sent %d times, want 1", n)
	}
}
