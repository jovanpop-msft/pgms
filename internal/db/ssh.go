package db

// Connecting through an SSH bastion: pgMS opens the SSH session itself and
// every PostgreSQL dial of an SSH connection is a TCP channel the bastion
// opens to the database host (README § SSH tunnel). pgmo.WithPoolConfig puts
// the tunnel's DialFunc on every configuration pgmo.Connect builds, so other
// databases and query sessions go through the tunnel too.

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

// ErrSSHAuth wraps a failure the SSH bastion's authentication decided: a
// refused password or key, a wrong passphrase, a missing secret.
var ErrSSHAuth = errors.New("SSH authentication failed")

// ErrToolsDirectOnly is Options' refusal on an SSH connection: pg_dump,
// pg_restore and pg_dumpall would connect around the tunnel.
var ErrToolsDirectOnly = errors.New("the client tools (pg_dump, pg_restore, pg_dumpall) run only on a direct connection, not through an SSH tunnel")

// UnknownHostKeyError is an SSH host whose key no known_hosts file holds.
// The Connect dialog asks whether to trust it (TrustHostKey) and retries; the
// command line, which never pins, reports it.
type UnknownHostKeyError struct {
	// Address is the SSH host as dialled, "host:port".
	Address string
	Key     ssh.PublicKey
}

func (e *UnknownHostKeyError) Error() string {
	return fmt.Sprintf("the SSH host key of %s is not known (%s %s)", e.Address, e.Key.Type(), e.Fingerprint())
}

// Fingerprint is the key's SHA256 fingerprint, as ssh-keygen -l prints it.
func (e *UnknownHostKeyError) Fingerprint() string { return ssh.FingerprintSHA256(e.Key) }

// TrustHostKey pins e's key in pgMS's known_hosts (config.KnownHostsPath),
// hashed, so the next connect accepts it.
func TrustHostKey(e *UnknownHostKeyError) error {
	path := config.KnownHostsPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	line := knownhosts.Line([]string{knownhosts.HashHostname(knownhosts.Normalize(e.Address))}, e.Key) + "\n"
	if old, err := os.ReadFile(path); err == nil && len(old) > 0 && old[len(old)-1] != '\n' {
		line = "\n" + line // a hand edit left the last line open
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(line); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// knownHostsFiles are the files host keys are checked against: the user's
// and the system's OpenSSH files, read only, and pgMS's own.
func knownHostsFiles() []string {
	var files []string
	if home, err := os.UserHomeDir(); err == nil {
		files = append(files, filepath.Join(home, ".ssh", "known_hosts"))
	}
	if runtime.GOOS == "windows" {
		files = append(files, filepath.Join(os.Getenv("ProgramData"), "ssh", "ssh_known_hosts"))
	} else {
		files = append(files, "/etc/ssh/ssh_known_hosts")
	}
	return append(files, config.KnownHostsPath())
}

// hostKeyCallback checks a host key against knownHostsFiles: an unknown key
// is *UnknownHostKeyError, a changed or revoked one an error saying what to
// do. known is the same check with knownhosts' own errors, for
// knownAlgorithms.
func hostKeyCallback() (verify, known ssh.HostKeyCallback, err error) {
	var files []string
	for _, f := range knownHostsFiles() {
		if _, err := os.Stat(f); err != nil {
			continue
		}
		// x/crypto passes over a line it cannot read, but fails a file with no
		// other (an untyped error), which would block every connect.
		if _, err := knownhosts.New(f); err != nil && strings.Contains(err.Error(), "no valid entries") {
			continue
		}
		files = append(files, f)
	}
	check := func(string, net.Addr, ssh.PublicKey) error { return &knownhosts.KeyError{} }
	if len(files) > 0 {
		var err error
		if check, err = knownhosts.New(files...); err != nil {
			return nil, nil, fmt.Errorf("reading known_hosts: %w", err)
		}
	}
	return func(host string, remote net.Addr, key ssh.PublicKey) error {
		err := check(host, remote, key)
		var revoked *knownhosts.RevokedError
		var keyErr *knownhosts.KeyError
		if cert, ok := key.(*ssh.Certificate); ok && err != nil {
			// Not vouched for: as in OpenSSH it counts as its plain key, which
			// the server proved it holds, unless the CA is revoked.
			if caErr := check(host, remote, cert.SignatureKey); errors.As(caErr, &revoked) {
				err = caErr
			} else {
				key = cert.Key
				err = check(host, remote, key)
			}
		}
		switch {
		case errors.As(err, &revoked):
			return fmt.Errorf("the SSH host key of %s is marked @revoked in %s line %d", host, revoked.Revoked.Filename, revoked.Revoked.Line)
		case errors.As(err, &keyErr):
			keys, _ := splitAuthorities(keyErr.Want)
			if len(keys) == 0 {
				return &UnknownHostKeyError{Address: host, Key: key}
			}
			want := keys[0]
			if i := slices.IndexFunc(keys, func(k knownhosts.KnownKey) bool { return k.Key.Type() == key.Type() }); i >= 0 {
				want = keys[i]
			}
			msg := fmt.Sprintf("the SSH host key of %s has CHANGED: the server sent %s %s, but %s line %d holds %s %s",
				host, key.Type(), ssh.FingerprintSHA256(key), want.Filename, want.Line, want.Key.Type(), ssh.FingerprintSHA256(want.Key))
			if want.Filename == config.KnownHostsPath() {
				return fmt.Errorf("%s. Find out why; if the change is expected, remove the old key with: ssh-keygen -R \"%s\" -f \"%s\"",
					msg, knownhosts.Normalize(host), want.Filename)
			}
			return fmt.Errorf("%s. Find out why; if the change is expected, fix that line", msg)
		}
		return err
	}, check, nil
}

// probeKey is a key of no real type: offered to a known_hosts callback, it
// fails with every key the files hold for the host in KeyError.Want.
type probeKey struct{}

func (probeKey) Type() string                        { return "pgms-probe" }
func (probeKey) Marshal() []byte                     { return []byte("pgms-probe") }
func (probeKey) Verify([]byte, *ssh.Signature) error { return errors.New("probe key") }

// splitAuthorities parts the host's own keys from the @cert-authority lines,
// which knownhosts lists among them unmarked: a CA's key signs host
// certificates and is no host's key, so it neither makes a host known nor
// its key a changed one.
func splitAuthorities(want []knownhosts.KnownKey) (keys, authorities []knownhosts.KnownKey) {
	for _, k := range want {
		if isAuthority(k) {
			authorities = append(authorities, k)
		} else {
			keys = append(keys, k)
		}
	}
	return keys, authorities
}

func isAuthority(k knownhosts.KnownKey) bool {
	data, err := os.ReadFile(k.Filename)
	if err != nil {
		return false
	}
	lines := bytes.Split(data, []byte("\n"))
	return k.Line >= 1 && k.Line <= len(lines) &&
		bytes.HasPrefix(bytes.TrimSpace(lines[k.Line-1]), []byte("@cert-authority"))
}

// knownAlgorithms is the host-key algorithms to ask addr for: those of the
// keys known for it first, so that a server preferring another key type does
// not read as a changed key, then every other plain one, so that a server
// left with none of the known types does. Certificates
// are asked for, and first, only when a @cert-authority line covers addr:
// nothing else can vouch for one.
func knownAlgorithms(check ssh.HostKeyCallback, addr string) []string {
	var keys, authorities []knownhosts.KnownKey
	var keyErr *knownhosts.KeyError
	if errors.As(check(addr, &net.TCPAddr{IP: net.IPv4zero}, probeKey{}), &keyErr) {
		keys, authorities = splitAuthorities(keyErr.Want)
	}
	var certs, algos []string
	for _, k := range keys {
		switch t := k.Key.Type(); t {
		case ssh.KeyAlgoRSA:
			algos = append(algos, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA)
		default:
			algos = append(algos, t)
		}
	}
	// KeyAlgoRSA last: an old server's only one.
	for _, a := range append(ssh.SupportedAlgorithms().HostKeys, ssh.KeyAlgoRSA) {
		if strings.Contains(a, "-cert-") {
			certs = append(certs, a)
		} else if !slices.Contains(algos, a) {
			algos = append(algos, a)
		}
	}
	if len(authorities) > 0 {
		return append(certs, algos...)
	}
	return algos
}

// errPasswordSent ends a login that asks for a password after t's was sent.
var errPasswordSent = errors.New("the SSH server did not accept the password alone")

// sshAuth is t's authentication; close ends what it opened (an agent
// connection) once the handshake is over, or to end it, and can be called
// more than once.
func sshAuth(t config.SSHTunnel) (methods []ssh.AuthMethod, close func(), err error) {
	close = func() {}
	switch t.Auth {
	case config.SSHAuthPassword:
		if t.Secret == "" {
			return nil, close, fmt.Errorf("%w: no SSH password", ErrSSHAuth)
		}
		// Sent once a login, by either method: a server offering both would
		// count a refused password twice, and a prompt after an accepted one
		// wants something else (a one-time code).
		sent := false
		password := func() (string, error) {
			sent = true
			return t.Secret, nil
		}
		answer := func(_, _ string, questions []string, echos []bool) ([]string, error) {
			switch {
			case len(questions) == 0:
				return nil, nil
			case sent:
				return nil, errPasswordSent
			case len(questions) == 1 && !echos[0]:
				sent = true
				return []string{t.Secret}, nil
			}
			return nil, errors.New("the SSH server asked for more than a password")
		}
		return []ssh.AuthMethod{ssh.PasswordCallback(password), ssh.KeyboardInteractive(answer)}, close, nil
	case config.SSHAuthKey:
		signer, err := keySigner(t)
		if err != nil {
			return nil, close, err
		}
		return []ssh.AuthMethod{ssh.PublicKeys(signer)}, close, nil
	case config.SSHAuthAgent:
		if runtime.GOOS == "windows" {
			return nil, close, errors.New("the SSH agent is not supported on Windows; use a key file or a password")
		}
		sock := os.Getenv("SSH_AUTH_SOCK")
		if sock == "" {
			return nil, close, errors.New("no SSH agent: SSH_AUTH_SOCK is not set")
		}
		conn, err := net.Dial("unix", sock)
		if err != nil {
			return nil, close, fmt.Errorf("SSH agent: %w", err)
		}
		return []ssh.AuthMethod{ssh.PublicKeysCallback(agent.NewClient(conn).Signers)}, func() { conn.Close() }, nil
	}
	return nil, close, fmt.Errorf("unknown SSH authentication %q", t.Auth)
}

// keySigner reads t's OpenSSH private key, decrypting it with t.Secret when
// it is encrypted.
func keySigner(t config.SSHTunnel) (ssh.Signer, error) {
	path := t.KeyFile
	if rest, ok := strings.CutPrefix(path, "~"); ok && (rest == "" || rest[0] == '/' || rest[0] == '\\') {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, rest)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("SSH key file: %w", err)
	}
	if bytes.HasPrefix(data, []byte("PuTTY-User-Key-File")) {
		return nil, fmt.Errorf("%s is a PuTTY key; convert it to OpenSSH format with: puttygen \"%s\" -O private-openssh -o \"%s.openssh\"", path, path, path)
	}
	signer, err := ssh.ParsePrivateKey(data)
	if _, encrypted := errors.AsType[*ssh.PassphraseMissingError](err); encrypted {
		if t.Secret == "" {
			return nil, fmt.Errorf("%w: the SSH key %s is encrypted; enter its passphrase", ErrSSHAuth, path)
		}
		if signer, err = ssh.ParsePrivateKeyWithPassphrase(data, []byte(t.Secret)); err != nil {
			return nil, fmt.Errorf("%w: the passphrase of %s: %v", ErrSSHAuth, path, err)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("SSH key file %s: %w", path, err)
	}
	return signer, nil
}

// openSSH opens an SSH session to t's bastion, bounded by ctx (and
// connectTimeout when ctx has no deadline).
func openSSH(ctx context.Context, t config.SSHTunnel) (*ssh.Client, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, connectTimeout)
		defer cancel()
	}
	methods, closeAuth, err := sshAuth(t)
	defer closeAuth()
	if err != nil {
		return nil, err
	}
	check, known, err := hostKeyCallback()
	if err != nil {
		return nil, err
	}
	port := strconv.Itoa(t.SSHPort())
	// Lowercase for known_hosts, as OpenSSH looks a host up.
	addr := net.JoinHostPort(strings.ToLower(t.Host), port)
	cfg := &ssh.ClientConfig{
		User: t.User, Auth: methods, HostKeyCallback: check,
		HostKeyAlgorithms: knownAlgorithms(known, addr),
	}
	var d net.Dialer
	nc, err := d.DialContext(ctx, "tcp", net.JoinHostPort(t.Host, port))
	if err != nil {
		return nil, fmt.Errorf("could not reach the SSH host %s: %w", addr, err)
	}
	stop := context.AfterFunc(ctx, func() {
		nc.Close()
		closeAuth() // the handshake can be waiting for the agent instead
	})
	conn, chans, reqs, err := ssh.NewClientConn(nc, addr, cfg)
	if !stop() {
		if err == nil {
			conn.Close()
		}
		return nil, fmt.Errorf("SSH login to %s: %w", addr, ctx.Err())
	}
	if err != nil {
		nc.Close()
		// x/crypto has no typed error for a refused login; a keyboard-
		// interactive attempt the server fails before any prompt ends in
		// "unexpected message type 51" (USERAUTH_FAILURE) rather than
		// "unable to authenticate".
		if errors.Is(err, errPasswordSent) {
			return nil, fmt.Errorf("%w: %s@%s refused the password, or asks for more than one", ErrSSHAuth, t.User, addr)
		}
		if msg := err.Error(); strings.Contains(msg, "unable to authenticate") || strings.Contains(msg, "unexpected message type 51 ") {
			return nil, fmt.Errorf("%w: %s@%s refused the credentials", ErrSSHAuth, t.User, addr)
		} else if strings.Contains(strings.ToLower(msg), "too many authentication failures") {
			// A server at its limit (MaxAuthTries) disconnects instead of refusing.
			return nil, fmt.Errorf("%w: %s@%s refused the credentials and disconnected: too many authentication failures", ErrSSHAuth, t.User, addr)
		}
		return nil, err
	}
	return ssh.NewClient(conn, chans, reqs), nil
}

// sshTunnel is one SSH session, shared by every connection with the same
// config.SSHTunnel — route, authentication and secret, so a re-typed secret
// is always verified on a session of its own. A session that drops is
// replaced on the next dial.
//
// Each ServerConn holds a reference, and so does each dial and the channel it
// opened: a session pgx is still closing, or dials late for a cancel request,
// neither loses the SSH session under it nor leaves one open.
type sshTunnel struct {
	key  config.SSHTunnel
	refs int // guarded by tunnels.Mutex

	// opening guards client, done and refused. A channel rather than a mutex, so a
	// dial waiting for another's SSH login still ends with its own ctx.
	opening chan struct{}
	client  *ssh.Client
	done    chan struct{} // closed when client's connection ends
	// refused is the bastion's refusal of the password, which every dial gets
	// until a new connect (signIn) succeeds: a monitor's refreshes would otherwise send
	// it again and again, and could lock the account.
	refused error
}

var tunnels = struct {
	sync.Mutex
	m map[config.SSHTunnel]*sshTunnel
}{m: map[config.SSHTunnel]*sshTunnel{}}

// acquireTunnel is the tunnel for t, shared, with a reference the caller
// ends with release. Nothing is dialled until the first dial.
func acquireTunnel(t config.SSHTunnel) *sshTunnel {
	tunnels.Lock()
	defer tunnels.Unlock()
	tn := tunnels.m[t]
	if tn == nil {
		tn = &sshTunnel{key: t, opening: make(chan struct{}, 1)}
		tunnels.m[t] = tn
	}
	tn.refs++
	return tn
}

// retain adds a reference to tn itself, even one already released by all.
func (tn *sshTunnel) retain() {
	tunnels.Lock()
	defer tunnels.Unlock()
	tn.refs++
}

// release ends a reference; the last closes the session.
func (tn *sshTunnel) release() {
	tunnels.Lock()
	tn.refs--
	last := tn.refs == 0
	if last && tunnels.m[tn.key] == tn {
		delete(tunnels.m, tn.key)
	}
	tunnels.Unlock()
	for last {
		select {
		case tn.opening <- struct{}{}:
		default:
			return // a dial that began since: its own release closes the session
		}
		// Asked again now that no dial can take the session: one that began
		// since may be using it.
		unused := tn.unused()
		if unused && tn.client != nil {
			tn.client.Close()
			tn.client = nil
		}
		<-tn.opening
		// That dial's release may have found opening taken, and left the
		// session to this one.
		last = !unused && tn.unused()
	}
}

// unused reports whether nothing holds a reference on tn.
func (tn *sshTunnel) unused() bool {
	tunnels.Lock()
	defer tunnels.Unlock()
	return tn.refs == 0
}

// signIn is session for a new connect, which tries a refused password again.
func (tn *sshTunnel) signIn(ctx context.Context) error {
	_, _, err := tn.openSession(ctx, true)
	return err
}

// session is the live SSH session, opened (again) if there is none, and
// the channel closed when it ends.
func (tn *sshTunnel) session(ctx context.Context) (*ssh.Client, <-chan struct{}, error) {
	return tn.openSession(ctx, false)
}

func (tn *sshTunnel) openSession(ctx context.Context, retryRefused bool) (*ssh.Client, <-chan struct{}, error) {
	select {
	case tn.opening <- struct{}{}:
		defer func() { <-tn.opening }()
	case <-ctx.Done():
		return nil, nil, fmt.Errorf("SSH login to %s: %w", tn.key.Endpoint(), ctx.Err())
	}
	if tn.client != nil {
		select {
		case <-tn.done:
			tn.client = nil
		default:
			return tn.client, tn.done, nil
		}
	}
	if tn.refused != nil && !retryRefused {
		return nil, nil, tn.refused
	}
	c, err := openSSH(ctx, tn.key)
	if err != nil {
		// Any other failure says nothing about the password: a refusal stands.
		if tn.key.Auth == config.SSHAuthPassword && errors.Is(err, ErrSSHAuth) {
			tn.refused = err
		}
		return nil, nil, err
	}
	done := make(chan struct{})
	go func() { _ = c.Wait(); close(done) }()
	go keepAlive(c, done, keepAliveInterval, keepAliveTimeout)
	tn.client, tn.done, tn.refused = c, done, nil
	return c, done, nil
}

// keepAliveInterval and keepAliveTimeout find a session whose network went
// away without a word (a suspended laptop, a changed VPN), which TCP can take
// a quarter of an hour to report. The timeout is long, as the reply queues
// behind whatever the bastion is sending.
const (
	keepAliveInterval = 30 * time.Second
	keepAliveTimeout  = 60 * time.Second
)

// keepAlive asks the bastion for an answer every interval and closes c when one
// takes longer than timeout; done ends it.
func keepAlive(c *ssh.Client, done <-chan struct{}, interval, timeout time.Duration) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return
		case <-tick.C:
		}
		answered := make(chan struct{})
		go func() {
			// A refusal is an answer; an error ends the session, closing done.
			_, _, _ = c.SendRequest("keepalive@openssh.com", true, nil)
			close(answered)
		}()
		select {
		case <-answered:
		case <-done:
			return
		case <-time.After(timeout):
			c.Close()
			return
		}
	}
}

// dial is the pool's pgconn.DialFunc: a channel from the bastion to addr.
func (tn *sshTunnel) dial(ctx context.Context, _, addr string) (net.Conn, error) {
	tn.retain()
	conn, done, err := tn.open(ctx, addr)
	if err != nil {
		tn.release()
		return nil, err
	}
	return newTunnelConn(conn, tunnelAddr(addr), done, tn.release), nil
}

// open is dial's channel and its session's done. A session found dead on
// the way is replaced once.
func (tn *sshTunnel) open(ctx context.Context, addr string) (net.Conn, <-chan struct{}, error) {
	for try := 0; ; try++ {
		c, done, err := tn.session(ctx)
		if err != nil {
			return nil, nil, err
		}
		conn, err := c.DialContext(ctx, "tcp", addr)
		if err == nil {
			return conn, done, nil
		}
		if oc, ok := errors.AsType[*ssh.OpenChannelError](err); ok {
			hint := ""
			if oc.Reason == ssh.Prohibited {
				hint = " (does the bastion allow TCP forwarding, AllowTcpForwarding?)"
			}
			return nil, nil, fmt.Errorf("the SSH bastion %s could not open a channel to %s: %s%s", tn.key.Endpoint(), addr, oc.Message, hint)
		}
		if try > 0 || ctx.Err() != nil {
			return nil, nil, fmt.Errorf("SSH channel to %s: %w", addr, err)
		}
		// Not the bastion's answer: the session is dead, or dying before done
		// says so.
		c.Close()
		<-done
	}
}

// tunnelAddr is a "host:port" as a TCP net.Addr whose String is that text.
type tunnelAddr string

func (tunnelAddr) Network() string  { return "tcp" }
func (a tunnelAddr) String() string { return string(a) }

// lendable is the pool's PrepareConn: a connection whose SSH session has
// ended is dropped rather than lent, as a fresh one dials a new session.
func lendable(_ context.Context, c *pgx.Conn) (bool, error) {
	nc := c.PgConn().Conn()
	for tc, ok := nc.(*tls.Conn); ok; tc, ok = nc.(*tls.Conn) {
		nc = tc.NetConn()
	}
	tc, ok := nc.(*tunnelConn)
	return !ok || !tc.retired(), nil
}

// dialSSH is dial for a connection through an SSH bastion: co's settings
// on a pool whose every dial is a channel through the tunnel, the database
// host resolved by the bastion. Never a direct dial.
func dialSSH(ctx context.Context, opts config.Connection, co pgmo.ConnectionOptions, role Role) (*ServerConn, error) {
	if err := config.ValidateSSH(opts); err != nil {
		return nil, err
	}
	tn := acquireTunnel(opts.SSH)
	// Signed in first: pgx tries a failed dial again for sslmode=prefer, and a
	// refused password tried twice can lock the account.
	if err := tn.signIn(ctx); err != nil {
		tn.release()
		return nil, err
	}
	srv, err := pgmo.Connect(ctx, co, pgmo.WithPoolConfig(func(cfg *pgxpool.Config) {
		cfg.ConnConfig.DialFunc = tn.dial
		cfg.ConnConfig.LookupFunc = func(_ context.Context, host string) ([]string, error) { return []string{host}, nil }
		cfg.PrepareConn = lendable
	}))
	if err != nil {
		tn.release()
		return nil, err
	}
	sc := newServerConn(ctx, opts, srv, role)
	sc.tunnel = tn
	return sc, nil
}
