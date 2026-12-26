package db

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/radix29/pgms/internal/config"
)

// sshAgentTimeout bounds the agent dial and its requests.
const sshAgentTimeout = 10 * time.Second

// sshPPKHint is how a PuTTY key becomes one pgMS reads.
const sshPPKHint = "puttygen key.ppk -O private-openssh -o key"

// sshAuthSelected, nil but in tests, runs as AuthCallback returns method,
// with latch, which latches a cancel without interrupting I/O.
var sshAuthSelected func(method string, latch func())

// sshCredentials are a profile's credentials, resolved before any dial;
// the handshake only reads them (FR-051: no prompt inside it).
type sshCredentials struct {
	method   config.SSHAuth
	signers  func() ([]ssh.Signer, error)
	password func() []byte
	close    func()
	// committed is the pin a TOFU acceptance wrote, nil for none.
	committed *committedDecision
}

// resolveSSHCredentials resolves s's credentials: the key file read and
// parsed, decrypted with passphrase; the password read only by the
// handshake. The agent is refused on Windows before any agent access.
func resolveSSHCredentials(s *config.SSHSettings, password, passphrase func() []byte) (*sshCredentials, error) {
	switch s.Auth {
	case config.SSHAuthPassword:
		if password == nil {
			return nil, newSSHError(ReasonSecretMissing, SSHPhaseStart, errors.New("ssh: no password"))
		}
		return &sshCredentials{method: s.Auth, password: password}, nil
	case config.SSHAuthAgent:
		if runtime.GOOS == "windows" {
			return nil, newSSHError(ReasonUnsupported, SSHPhaseStart, errors.New("the SSH agent is not supported on Windows"))
		}
		return agentCredentials(os.Getenv("SSH_AUTH_SOCK")), nil
	case config.SSHAuthKey:
		signer, err := loadSSHKey(s.KeyFile, passphrase)
		if err != nil {
			return nil, err
		}
		return &sshCredentials{method: s.Auth, signers: func() ([]ssh.Signer, error) { return []ssh.Signer{signer}, nil }}, nil
	}
	return nil, newSSHError(ReasonUnsupported, SSHPhaseStart, errors.New("unknown SSH auth method"))
}

// loadSSHKey reads and parses an OpenSSH or PEM key file; a .ppk is
// refused by name, unread.
func loadSSHKey(path string, passphrase func() []byte) (ssh.Signer, error) {
	if strings.EqualFold(filepath.Ext(path), ".ppk") {
		e := newSSHError(ReasonUnsupported, SSHPhaseStart, errors.New("ssh: a PuTTY key"))
		e.keyHint = "PuTTY keys are not supported; convert with: " + sshPPKHint
		return nil, e
	}
	pem, err := config.ReadKeyFile(path)
	if err != nil {
		e := newSSHError(ReasonUnsupported, SSHPhaseStart, err)
		if pe, ok := errors.AsType[*config.PolicyError](err); ok && pe.Name == "Key file" {
			e.keyHint = pe.Error()
		}
		return nil, e
	}
	signer, err := ssh.ParsePrivateKey(pem)
	if _, ok := errors.AsType[*ssh.PassphraseMissingError](err); ok {
		var pass []byte
		if passphrase != nil {
			pass = passphrase()
		}
		if pass == nil {
			return nil, newSSHError(ReasonSecretMissing, SSHPhaseStart, err)
		}
		signer, err = ssh.ParsePrivateKeyWithPassphrase(pem, pass)
	}
	switch {
	case errors.Is(err, x509.IncorrectPasswordError):
		return nil, newSSHError(ReasonAuthFailed, SSHPhaseStart, err)
	case err != nil:
		return nil, newSSHError(ReasonUnsupported, SSHPhaseStart, err)
	}
	return signer, nil
}

// agentCredentials are the agent at sock's keys, dialled when the
// handshake asks for them.
func agentCredentials(sock string) *sshCredentials {
	var conn net.Conn
	c := &sshCredentials{method: config.SSHAuthAgent}
	c.close = func() {
		if conn != nil {
			conn.Close()
			conn = nil
		}
	}
	c.signers = func() ([]ssh.Signer, error) {
		c.close()
		nc, err := net.DialTimeout("unix", sock, sshAgentTimeout)
		if err != nil {
			return nil, err
		}
		conn = nc
		conn.SetDeadline(time.Now().Add(sshAgentTimeout))
		return agent.NewClient(conn).Signers()
	}
	return c
}

// dialErrKind is a failed TCP dial's err field.
func dialErrKind(err error) string {
	var dns *net.DNSError
	var ne net.Error
	var errno syscall.Errno
	switch {
	case errors.As(err, &dns):
		return "dns"
	case errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	case !errors.As(err, &errno):
		return "other"
	// Winsock's codes: WSAECONNREFUSED, WSAENETUNREACH, WSAEHOSTUNREACH.
	case errno == syscall.ECONNREFUSED || runtime.GOOS == "windows" && errno == 10061:
		return "refused"
	case errno == syscall.ENETUNREACH || errno == syscall.EHOSTUNREACH || runtime.GOOS == "windows" && (errno == 10051 || errno == 10065):
		return "unreachable"
	}
	return "other"
}

// sshHandshake dials addr and runs the SSH handshake and authentication
// as user on attempt a until deadline, recording the tcp, handshake and
// auth phases. Any failure is a's recorded candidate. The caller marks
// the attempt done.
func sshHandshake(ctx context.Context, a *sshAttempt, addr, user string, creds *sshCredentials, hostKey ssh.HostKeyCallback, hostKeyAlgos []string, deadline time.Time) (ssh.Conn, <-chan ssh.NewChannel, <-chan *ssh.Request, error) {
	if creds.close != nil {
		defer creds.close()
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	nc, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		if ctx.Err() != nil {
			kind := "other"
			if isSSHDeadline(ctx.Err()) {
				kind = "timeout"
			}
			return nil, nil, nil, a.fail(classifySSH(ctx.Err(), SSHPhaseTCP), SSHPhaseTCP, ctx.Err(), SSHField{"addr", addr}, SSHField{"err", kind})
		}
		return nil, nil, nil, a.fail(ReasonUnreachable, SSHPhaseTCP, err, SSHField{"addr", addr}, SSHField{"err", dialErrKind(err)})
	}
	ip, _, _ := net.SplitHostPort(nc.RemoteAddr().String())
	a.ok(SSHField{"addr", addr}, SSHField{"ip", ip})
	a.enter(SSHPhaseHandshake)
	st := newSSHAuthState(a, creds, deadline)
	// The cause is latched before the stalled I/O is interrupted.
	stop := context.AfterFunc(ctx, func() {
		st.latch(ctx.Err())
		nc.SetDeadline(time.Unix(1, 0))
	})
	cfg := &ssh.ClientConfig{User: user, HostKeyCallback: hostKey, HostKeyAlgorithms: hostKeyAlgos, AuthCallback: st.next,
		BannerCallback: func(b string) error { st.mu.Lock(); st.bannerLen += len(b); st.mu.Unlock(); return nil }}
	c, chans, reqs, err := ssh.NewClientConn(nc, addr, cfg)
	if !stop() {
		st.latch(ctx.Err())
		if err == nil {
			c.Close()
			err = ctx.Err()
		}
	}
	if err != nil {
		nc.Close()
		return nil, nil, nil, st.failure(err)
	}
	st.mu.Lock()
	yielded := st.yielded
	st.mu.Unlock()
	if !yielded {
		c.Close()
		alg := c.(ssh.AlgorithmsConnMetadata).Algorithms()
		st.advance(c, &alg)
		return nil, nil, nil, a.fail(ReasonAuthUnsupported, SSHPhaseAuth, errors.New("authenticated without a credential"), st.fields("none_accepted")...)
	}
	a.ok(st.fields("")...)
	return c, chans, reqs, nil
}

// sshAuthState is one handshake's authentication: the latch, the phase,
// the methods pgMS returned and what the trace reports of them.
type sshAuthState struct {
	a        *sshAttempt
	creds    *sshCredentials
	deadline time.Time

	mu        sync.Mutex
	cause     error // the latched timeout or cancel
	phase     SSHPhase
	yielded   bool // a credential reached the server
	kiRefused bool
	kiRounds  int
	methods   []string // returned by next, in order
	allowed   []string
	agentKeys int
	offered   []string
	kiPrompts int
	kiEcho    []string
	bannerLen int
}

func newSSHAuthState(a *sshAttempt, creds *sshCredentials, deadline time.Time) *sshAuthState {
	return &sshAuthState{a: a, creds: creds, deadline: deadline, phase: SSHPhaseHandshake}
}

// latch records cause, first one wins, in the current phase.
func (st *sshAuthState) latch(cause error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.cause == nil {
		st.cause = cause
	}
}

// latched is the latched cause, or the deadline's once it has passed.
func (st *sshAuthState) latched() error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.cause == nil && !time.Now().Before(st.deadline) {
		st.cause = context.DeadlineExceeded
	}
	return st.cause
}

// advance moves the attempt from handshake to auth at the first
// AuthCallback, unless a cause is latched.
func (st *sshAuthState) advance(md ssh.ConnMetadata, alg *ssh.NegotiatedAlgorithms) bool {
	st.mu.Lock()
	if st.cause != nil || st.phase == SSHPhaseAuth {
		ok := st.cause == nil
		st.mu.Unlock()
		return ok
	}
	st.phase = SSHPhaseAuth
	st.mu.Unlock()
	var client, server string
	if md != nil {
		client, server = string(md.ClientVersion()), serverVersionToken(md.ServerVersion())
	}
	st.a.ok(nonEmpty([]SSHField{{"client", client}, {"server_version", server}, {"kex", alg.KeyExchange}, {"hostkey_alg", alg.HostKey}, {"cipher", alg.Write.Cipher}, {"mac", alg.Write.MAC}})...)
	st.a.enter(SSHPhaseAuth)
	return true
}

// failure is a's candidate for a NewClientConn error: one already
// recorded, else a refusal of the host key — a trust read past the
// deadline included (FR-034) — else the latched cause, else a protocol
// failure of the phase.
func (st *sshAuthState) failure(err error) error {
	se, typed := errors.AsType[*SSHError](err)
	if typed && se.AttemptID != "" {
		return se
	}
	st.mu.Lock()
	cause, phase := st.cause, st.phase
	st.mu.Unlock()
	switch {
	case typed:
		return st.a.failAs(se)
	case cause != nil:
		return st.latchedFail(cause, phase)
	case phase == SSHPhaseAuth:
		return st.a.fail(ReasonAuthFailed, SSHPhaseAuth, err, st.fields("transport")...)
	}
	return st.a.fail(ReasonHandshakeFailed, SSHPhaseHandshake, err, negotiationFields(err)...)
}

// negotiationFields are a negotiation failure's fields: what failed, our
// list, and the peer's names x/crypto knows, the rest counted.
func negotiationFields(err error) []SSHField {
	ne, ok := errors.AsType[*ssh.AlgorithmNegotiationError](err)
	if !ok {
		return nil
	}
	neg := "compression"
	switch {
	case ne.What == "key exchange":
		neg = "kex"
	case ne.What == "host key":
		neg = "hostkey"
	case strings.HasSuffix(ne.What, "cipher"):
		neg = "cipher"
	case strings.HasSuffix(ne.What, "MAC"):
		neg = "mac"
	}
	var known []string
	for _, a := range []ssh.Algorithms{ssh.SupportedAlgorithms(), ssh.InsecureAlgorithms()} {
		known = slices.Concat(known, a.KeyExchanges, a.Ciphers, a.MACs, a.HostKeys)
	}
	var peer []string
	for _, p := range ne.RequestedAlgorithms {
		if slices.Contains(known, p) {
			peer = append(peer, p)
		}
	}
	fields := nonEmpty([]SSHField{{"neg", neg}, {"ours", strings.Join(ne.SupportedAlgorithms, ",")}, {"peer", strings.Join(peer, ",")}})
	if n := len(ne.RequestedAlgorithms) - len(peer); n > 0 {
		fields = append(fields, SSHField{"peer_other", strconv.Itoa(n)})
	}
	return fields
}

// serverVersionToken is the server version's allowlisted token, else
// other (contracts/ssh-trace.md § Peer text).
func serverVersionToken(v []byte) string {
	tok, _, _ := strings.Cut(strings.TrimPrefix(string(v), "SSH-2.0-"), " ")
	if tok == "Go" || serverVersionPattern.MatchString(tok) {
		return tok
	}
	return "other"
}

var serverVersionPattern = regexp.MustCompile(`^(OpenSSH|OpenSSH_for_Windows|dropbear|libssh|PuTTY_Release)_[0-9][0-9.]{0,11}(p[0-9]{1,2})?$`)

func (st *sshAuthState) latchedFail(cause error, phase SSHPhase) *SSHError {
	if phase != SSHPhaseAuth {
		return st.a.fail(classifySSH(cause, phase), phase, cause)
	}
	outcome := "cancelled"
	if isSSHDeadline(cause) {
		outcome = "timeout"
	}
	return st.a.fail(classifySSH(cause, phase), phase, cause, st.fields(outcome)...)
}

// next is ClientConfig.AuthCallback: the next pgMS method the server
// allows, each tried once.
func (st *sshAuthState) next(ctx *ssh.ClientAuthContext) (ssh.AuthMethod, error) {
	if cause := st.latched(); cause != nil {
		st.mu.Lock()
		phase := st.phase
		st.mu.Unlock()
		return nil, st.latchedFail(cause, phase)
	}
	st.mu.Lock()
	initial := st.phase == SSHPhaseHandshake
	st.mu.Unlock()
	// A nil list on the first call is no decoded reply to none.
	if initial && ctx.AllowedMethods == nil {
		return nil, nil
	}
	if !st.advance(ctx.Metadata, &ctx.Algorithms) {
		return st.next(ctx)
	}
	st.mu.Lock()
	st.allowed = ctx.AllowedMethods
	if st.kiRefused {
		st.mu.Unlock()
		return nil, st.a.fail(ReasonAuthUnsupported, SSHPhaseAuth, errors.New("keyboard-interactive challenge refused"), st.fields("unsupported")...)
	}
	order := []string{"publickey"}
	if st.creds.method == config.SSHAuthPassword {
		order = []string{"password", "keyboard-interactive"}
	}
	method := ""
	for _, m := range order {
		if slices.Contains(ctx.AllowedMethods, m) && !slices.Contains(st.methods, m) {
			method = m
			break
		}
	}
	if method == "" {
		st.mu.Unlock()
		outcome := "exhausted"
		if len(ctx.PartialSuccessMethods) > 0 {
			outcome = "partial"
		}
		return nil, st.a.fail(ReasonAuthFailed, SSHPhaseAuth, errors.New("no method left"), st.fields(outcome)...)
	}
	st.methods = append(st.methods, method)
	st.mu.Unlock()
	if sshAuthSelected != nil {
		sshAuthSelected(method, func() { st.latch(context.Canceled) })
	}
	switch method {
	case "password":
		return ssh.PasswordCallback(st.password), nil
	case "keyboard-interactive":
		return ssh.KeyboardInteractive(st.challenge), nil
	}
	return ssh.PublicKeysCallback(st.signers), nil
}

// errSSHLatched fails a credential callback once a cause is latched.
var errSSHLatched = errors.New("ssh: attempt ended")

func (st *sshAuthState) password() (string, error) {
	if st.latched() != nil {
		return "", errSSHLatched
	}
	if st.creds.password == nil {
		return "", errors.New("ssh: no password")
	}
	pw := string(st.creds.password())
	st.mu.Lock()
	st.yielded = true
	st.mu.Unlock()
	return pw, nil
}

// challenge answers one round with one hidden prompt with the password;
// an empty round is answered empty. Anything else is refused, for good.
func (st *sshAuthState) challenge(_, _ string, questions []string, echos []bool) ([]string, error) {
	if st.latched() != nil {
		return nil, errSSHLatched
	}
	if len(questions) == 0 {
		return nil, nil
	}
	st.mu.Lock()
	st.kiRounds++
	st.kiPrompts += len(questions)
	for _, e := range echos {
		flag := "0"
		if e {
			flag = "1"
		}
		st.kiEcho = append(st.kiEcho, flag)
	}
	if st.kiRounds > 1 || len(questions) != 1 || echos[0] {
		st.kiRefused = true
		st.mu.Unlock()
		return nil, errors.New("keyboard-interactive challenge refused")
	}
	st.mu.Unlock()
	pw, err := st.password()
	return []string{pw}, err
}

// signers are the credentials' keys, each wrapped to check the latch
// before it signs; a signer without SignWithAlgorithm is skipped.
func (st *sshAuthState) signers() ([]ssh.Signer, error) {
	if st.latched() != nil {
		return nil, errSSHLatched
	}
	ss, err := st.creds.signers()
	if err != nil {
		return nil, err
	}
	var out []ssh.Signer
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.creds.method == config.SSHAuthAgent {
		st.agentKeys = len(ss)
	}
	for _, s := range ss {
		as, ok := s.(ssh.AlgorithmSigner)
		if !ok {
			continue
		}
		st.offered = append(st.offered, ssh.FingerprintSHA256(s.PublicKey()))
		w := latchSigner{as, st}
		if m, ok := s.(ssh.MultiAlgorithmSigner); ok {
			out = append(out, latchMultiSigner{w, m})
		} else {
			out = append(out, w)
		}
	}
	return out, nil
}

// latchSigner checks the latch before each signature, which yields the
// credential.
type latchSigner struct {
	ssh.AlgorithmSigner
	st *sshAuthState
}

func (s latchSigner) Sign(r io.Reader, data []byte) (*ssh.Signature, error) {
	return s.sign(func() (*ssh.Signature, error) { return s.AlgorithmSigner.Sign(r, data) })
}

func (s latchSigner) SignWithAlgorithm(r io.Reader, data []byte, alg string) (*ssh.Signature, error) {
	return s.sign(func() (*ssh.Signature, error) { return s.AlgorithmSigner.SignWithAlgorithm(r, data, alg) })
}

func (s latchSigner) sign(f func() (*ssh.Signature, error)) (*ssh.Signature, error) {
	if s.st.latched() != nil {
		return nil, errSSHLatched
	}
	sig, err := f()
	if err == nil {
		s.st.mu.Lock()
		s.st.yielded = true
		s.st.mu.Unlock()
	}
	return sig, err
}

type latchMultiSigner struct {
	latchSigner
	m ssh.MultiAlgorithmSigner
}

func (s latchMultiSigner) Algorithms() []string { return s.m.Algorithms() }

// sshAuthMethods are the method names the auth line keeps.
var sshAuthMethods = []string{"none", "publickey", "password", "keyboard-interactive"}

// fields are the auth line's fields, outcome last when set.
func (st *sshAuthState) fields(outcome string) []SSHField {
	st.mu.Lock()
	defer st.mu.Unlock()
	var allowed []string
	other := 0
	for _, m := range st.allowed {
		if slices.Contains(sshAuthMethods, m) {
			allowed = append(allowed, m)
		} else {
			other++
		}
	}
	if other > 0 {
		allowed = append(allowed, "other="+strconv.Itoa(other))
	}
	f := []SSHField{{"allowed", strings.Join(allowed, ",")}, {"methods", strings.Join(st.methods, ",")}}
	if st.creds.method == config.SSHAuthAgent {
		f = append(f, SSHField{"agent_keys", strconv.Itoa(st.agentKeys)})
	}
	f = append(f, SSHField{"offered", strings.Join(st.offered, ",")})
	if st.kiPrompts > 0 {
		f = append(f, SSHField{"ki_prompts", strconv.Itoa(st.kiPrompts)}, SSHField{"ki_echo", strings.Join(st.kiEcho, ",")})
	}
	if st.bannerLen > 0 {
		f = append(f, SSHField{"banner_len", strconv.Itoa(st.bannerLen)})
	}
	return nonEmpty(append(f, SSHField{"outcome", outcome}))
}

// nonEmpty is f without its empty values: a field without a value is
// omitted.
func nonEmpty(f []SSHField) []SSHField {
	return slices.DeleteFunc(f, func(x SSHField) bool { return x.Value == "" })
}
