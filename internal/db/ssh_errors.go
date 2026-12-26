package db

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/crypto/ssh"
)

// SSHPhase is the step of an SSH-route attempt a trace line or an error
// names (contracts/ssh-trace.md § Line format).
type SSHPhase string

const (
	SSHPhaseStart     SSHPhase = "start"
	SSHPhaseTCP       SSHPhase = "tcp"
	SSHPhaseHandshake SSHPhase = "handshake"
	SSHPhaseHostKey   SSHPhase = "hostkey"
	SSHPhaseAuth      SSHPhase = "auth"
	SSHPhaseChannel   SSHPhase = "channel"
	SSHPhasePG        SSHPhase = "pg"
	SSHPhaseSession   SSHPhase = "session"
	// SSHPhaseWait is an operation's deadline expiring with no attempt in
	// progress.
	SSHPhaseWait SSHPhase = "wait"
)

// The typed reasons of an SSH-route failure. The ssh-* values reach the CLI
// envelope; the pg-* values and canceled are the trace's only.
const (
	ReasonUnsupported        = "ssh-unsupported"
	ReasonTLSConflict        = "ssh-tls-conflict"
	ReasonUnreachable        = "ssh-unreachable"
	ReasonForwardingRefused  = "ssh-forwarding-refused"
	ReasonTargetUnreachable  = "ssh-target-unreachable"
	ReasonChannelLimit       = "ssh-channel-limit"
	ReasonChannelRefused     = "ssh-channel-refused"
	ReasonHandshakeFailed    = "ssh-handshake-failed"
	ReasonAuthUnsupported    = "ssh-auth-unsupported"
	ReasonServiceStub        = "ssh-service-stub"
	ReasonHostUnknown        = "ssh-host-unknown"
	ReasonHostKeyMismatch    = "ssh-host-key-mismatch"
	ReasonHostKeyRevoked     = "ssh-host-key-revoked"
	ReasonTrustStore         = "ssh-trust-store"
	ReasonAuthFailed         = "ssh-auth-failed"
	ReasonSecretMissing      = "ssh-secret-missing"
	ReasonRouteNotAuthorized = "ssh-route-not-authorized"
	ReasonTimeout            = "ssh-timeout"
	ReasonPGTLS              = "pg-tls"
	ReasonPGCertName         = "pg-cert-name"
	ReasonPGAuth             = "pg-auth"
	ReasonPGOther            = "pg-other"
	ReasonCanceled           = "canceled"
)

// sshMessages is each reason's local text, the only text a final SSHError
// renders besides its attempt id and allowlisted fields.
var sshMessages = map[string]string{
	ReasonUnsupported:        "This SSH setting is not supported",
	ReasonTLSConflict:        "sslrootcert=system needs sslmode=verify-full on an SSH route",
	ReasonUnreachable:        "The SSH server could not be reached",
	ReasonForwardingRefused:  "The SSH server refused TCP forwarding",
	ReasonTargetUnreachable:  "The SSH server could not reach the database host",
	ReasonChannelLimit:       "The SSH session has no free channel",
	ReasonChannelRefused:     "The SSH server refused the channel",
	ReasonHandshakeFailed:    "SSH negotiation failed",
	ReasonAuthUnsupported:    "The SSH server asked for an authentication pgMS does not support",
	ReasonServiceStub:        "pgMS could not prepare its connection service file",
	ReasonHostUnknown:        "The SSH host key is not trusted",
	ReasonHostKeyMismatch:    "The SSH host key does not match the trusted key",
	ReasonHostKeyRevoked:     "The SSH host key is revoked",
	ReasonTrustStore:         "The SSH trust store could not be used",
	ReasonAuthFailed:         "SSH authentication failed",
	ReasonSecretMissing:      "The saved SSH secret is not available",
	ReasonRouteNotAuthorized: "This SSH route is not authorized",
	ReasonTimeout:            "The SSH connection timed out",
	ReasonPGTLS:              "PostgreSQL TLS handshake failed",
	ReasonPGCertName:         "The PostgreSQL certificate does not match the host name",
	ReasonPGAuth:             "PostgreSQL refused the login",
	ReasonPGOther:            "The PostgreSQL connection failed",
	ReasonCanceled:           "The SSH connection attempt was canceled",
}

// sshProvisionalText is what a provisional SSHError renders.
const sshProvisionalText = "The SSH connection attempt did not complete."

// errSSHBudget is the cause of the transport's own deadline.
var errSSHBudget = errors.New("ssh: connect budget exceeded")

// SSHField is one allowlisted key/value an SSHError carries.
type SSHField struct{ Key, Value string }

// sshFieldKeys are the Fields keys Error renders; any other is dropped.
var sshFieldKeys = []string{"route", "db", "ssh_user", "sqlstate", "auth_outcome", "allowed", "reject"}

var sqlstatePattern = regexp.MustCompile(`^[0-9A-Z]{5}$`)

// SSHError is every SSH-route failure internal/db returns. It is
// provisional — fixed text, no report — until the operation's settlement
// publishes it final. It has no Unwrap and is not a net.Error, so pgx keeps
// it as a dial error; its cause is for classification only (SSHCause).
type SSHError struct {
	Reason         string
	Phase          SSHPhase
	AttemptID      string // the failing attempt's own id
	ParentAttempt  string // its operation's, "" when it is the operation
	SessionAttempt string // a channel failure's session connect
	Fields         []SSHField
	// Trust refusals only.
	Store     string // pgms, user or system
	StorePath string
	StoreLine int           // 1-based; 0 is the whole file
	token     string        // the endpoint's known_hosts token, for the hint
	keyHint   string        // a refused key file's remedy: fixed text, never a path
	hostKey   ssh.PublicKey // an unknown host's key, for the TOFU prompt

	report []string
	final  bool
	cause  error
}

// newSSHError is a provisional error.
func newSSHError(reason string, phase SSHPhase, cause error) *SSHError {
	return &SSHError{Reason: reason, Phase: phase, cause: cause}
}

// publish is e made final, its report frozen as a copy of report; e is
// left provisional.
func (e *SSHError) publish(report []string) *SSHError {
	f := *e
	f.Fields = slices.Clone(e.Fields)
	f.report, f.final = slices.Clone(report), true
	return &f
}

// HostKeyOffer is an unknown host key the TOFU prompt shows: the endpoint's
// known_hosts token, the key type and its SHA256: fingerprint.
type HostKeyOffer struct {
	Token, Type, Fingerprint string
	key                      ssh.PublicKey
	committed                *committedDecision
}

// UnknownHostKey is the key of a host-unknown refusal, for the TOFU prompt.
func (e *SSHError) UnknownHostKey() (*HostKeyOffer, bool) {
	if e.Reason != ReasonHostUnknown || e.hostKey == nil {
		return nil, false
	}
	return &HostKeyOffer{Token: e.token, Type: e.hostKey.Type(), Fingerprint: ssh.FingerprintSHA256(e.hostKey), key: e.hostKey}, true
}

// NeedsPassphrase reports whether e is an encrypted key file given no
// passphrase, for the passphrase prompt.
func (e *SSHError) NeedsPassphrase() bool {
	_, ok := errors.AsType[*ssh.PassphraseMissingError](e.cause)
	return e.Reason == ReasonSecretMissing && ok
}

// Final reports whether e was published by its operation's settlement.
func (e *SSHError) Final() bool { return e.final }

// Report is the trace lines frozen when e was published, nil while it is
// provisional.
func (e *SSHError) Report() []string {
	if !e.final {
		return nil
	}
	return slices.Clone(e.report)
}

// Error is the reason's local text, the attempt id and the allowlisted
// fields — never the cause, peer text or a path — or, while e is
// provisional, the fixed text.
func (e *SSHError) Error() string {
	if !e.final {
		return sshProvisionalText
	}
	msg, ok := sshMessages[e.Reason]
	if !ok {
		msg = "The SSH connection failed"
	}
	var b strings.Builder
	b.WriteString(msg)
	b.WriteString(" (attempt=" + sshValue(e.AttemptID))
	for _, f := range e.Fields {
		if !slices.Contains(sshFieldKeys, f.Key) || f.Key == "sqlstate" && !sqlstatePattern.MatchString(f.Value) {
			continue
		}
		b.WriteString(" " + f.Key + "=" + sshValue(f.Value))
	}
	b.WriteString(")")
	if e.Reason == ReasonHostKeyMismatch || e.Reason == ReasonHostKeyRevoked {
		b.WriteString(e.hint())
	}
	if e.keyHint != "" {
		b.WriteString(". " + e.keyHint)
	}
	return b.String()
}

// hintGOOS is the platform the hint is quoted for.
var hintGOOS = runtime.GOOS

// hint is a trust refusal's remedy (contracts/trust-store.md § Pin
// removal): the ssh-keygen -R command for a pgMS pin, quoted for the
// platform, else the file and line to fix.
func (e *SSHError) hint() string {
	where := e.StorePath
	if e.StoreLine > 0 {
		where += ":" + strconv.Itoa(e.StoreLine)
	}
	if !hintPlain(where) {
		where = sshValue(where)
	}
	switch e.Store {
	case storePGMS:
		if hintPlain(e.token) && hintPlain(e.StorePath) && (hintGOOS != "windows" || !strings.ContainsAny(e.token+e.StorePath, "\"$`%")) {
			return ". Remove the old key with: ssh-keygen -R " + hintQuote(e.token) + " -f " + hintQuote(e.StorePath)
		}
		return ". Remove the old key for token=" + sshValue(e.token) + " from store=" + sshValue(e.StorePath)
	case storeUser:
		return ". The conflicting key is at " + where + "; fix it there"
	case storeSystem:
		return ". The conflicting key is at " + where
	}
	return ""
}

// hintPlain reports whether s has no control character, so it can be
// shown unquoted on one line.
func hintPlain(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// hintQuote is s quoted for hintGOOS's shells: POSIX single quotes, or
// double quotes on Windows.
func hintQuote(s string) string {
	if hintGOOS == "windows" {
		return `"` + s + `"`
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Is matches context.DeadlineExceeded and context.Canceled by e's cause.
func (e *SSHError) Is(target error) bool {
	switch target {
	case context.DeadlineExceeded:
		return isSSHDeadline(e.cause)
	case context.Canceled:
		return errors.Is(e.cause, context.Canceled)
	}
	return false
}

// SSHCause is the cause of the first SSHError in err's chain, for
// classification only, never for rendering; err itself when it holds none.
func SSHCause(err error) error {
	if se, ok := errors.AsType[*SSHError](err); ok {
		return se.cause
	}
	return err
}

func isSSHDeadline(err error) bool {
	return errors.Is(err, errSSHBudget) || errors.Is(err, context.DeadlineExceeded)
}

// classifySSH is err's reason, phase the attempt's at the applicable
// deadline: a typed SSHError wins; a deadline is ssh-timeout, or in phase
// pg — the channel already handed to pgx — pg-other, as a direct timeout;
// a cancellation is canceled. "" for anything else.
func classifySSH(err error, phase SSHPhase) string {
	if se, ok := errors.AsType[*SSHError](err); ok {
		return se.Reason
	}
	switch {
	case isSSHDeadline(err) && phase == SSHPhasePG:
		return ReasonPGOther

	case isSSHDeadline(err):
		return ReasonTimeout
	case errors.Is(err, context.Canceled):
		return ReasonCanceled
	}
	return ""
}

// pgReason is a PostgreSQL startup failure's reason and fields: a SQLSTATE
// of class 28 is pg-auth, a certificate naming another host pg-cert-name,
// any other TLS failure pg-tls.
func pgReason(err error) (string, []SSHField) {
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok {
		fields := []SSHField{{"stage", "other"}}
		reason := ReasonPGOther
		if strings.HasPrefix(pe.Code, "28") {
			fields[0].Value, reason = "auth", ReasonPGAuth
		}
		if sqlstatePattern.MatchString(pe.Code) {
			fields = append(fields, SSHField{"sqlstate", pe.Code})
		}
		return reason, fields
	}
	if _, ok := errors.AsType[x509.HostnameError](err); ok {
		return ReasonPGCertName, []SSHField{{"stage", "cert"}}
	}
	_, verify := errors.AsType[*tls.CertificateVerificationError](err)
	_, alert := errors.AsType[tls.AlertError](err)
	_, header := errors.AsType[tls.RecordHeaderError](err)
	_, authority := errors.AsType[x509.UnknownAuthorityError](err)
	_, invalid := errors.AsType[x509.CertificateInvalidError](err)
	if verify || alert || header || authority || invalid {
		return ReasonPGTLS, []SSHField{{"stage", "tls"}}
	}
	return ReasonPGOther, []SSHField{{"stage", "other"}}
}

// sshTunnelLostText is the text of a tunnel lost under an open session.
const sshTunnelLostText = "The SSH tunnel was lost."

// sshSafeText is an *SSHError's own text — a provisional one's is the
// fixed text — or a retired tunnel's as lost; ok false for any other error.
func sshSafeText(err error) (string, bool) {
	if se, ok := errors.AsType[*SSHError](err); ok {
		return se.Error(), true
	}
	if _, ok := errors.AsType[*TunnelRetiredError](err); ok {
		return sshTunnelLostText, true
	}
	return "", false
}

// SSHSessionStart is ctx for a dedicated session start on sc — query.Open,
// maintenance.Run — and the function that settles it, to be given the
// start's result, nil included. On an SSH route every dial of the start,
// pgx's fallbacks included, shares one AttemptRecorder that the option
// commits as Connect does: a startup failure becomes the final SSHError,
// any other error is returned as is. On a direct route ctx itself and a
// function returning err as is.
func (sc *ServerConn) SSHSessionStart(ctx context.Context) (context.Context, func(error) error) {
	if sc == nil || sc.ssh == nil {
		return ctx, func(err error) error { return err }
	}
	r := newAttemptRecorder("connect", sshTraceSink, sshStartFields(sc.ssh.snap)...)
	deadline, _ := ctx.Deadline()
	dctx := context.WithValue(withRecorder(ctx, r), opKey{}, ctx)
	return dctx, func(err error) error {
		_, conn := errors.AsType[*pgconn.ConnectError](err)
		_, ssh := errors.AsType[*SSHError](err)
		if !conn && !ssh {
			// Not a startup failure: the last startup succeeded.
			r.pgDone()
			r.commit(nil, deadline)
			return err
		}
		if se := r.commit(err, deadline); se != nil {
			return se
		}
		return err
	}
}

// sshValue is v as a trace or error value: bare when it is made of safe
// characters, else Go-quoted, so it never breaks the line.
func sshValue(v string) string {
	if v != "" && strings.Trim(v, sshSafe) == "" {
		return v
	}
	return strconv.Quote(v)
}

const sshSafe = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789._:/@[]+,=~-"
