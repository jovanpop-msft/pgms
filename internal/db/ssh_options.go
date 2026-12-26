package db

// An SSH route's connection options: its TLS resolved once and pinned, each
// key in one representation (data-model §3, D118–D123, D131, D150).

import (
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/sqltext"
)

// serviceStubRefs is the reference counting of config.ServiceStubs.
type serviceStubRefs interface {
	Acquire(name string) (string, error)
	Release(name string)
}

// sshPin is an SSH owner's pinned route: the snapshot it was authorized
// for, its effective TLS, and the owner's reference to the service stub
// (stub, "" with no service). Every rebuild of the owner's options reads it
// and nothing else.
type sshPin struct {
	Snap  config.RouteSnapshot
	TLS   config.EffectiveTLS
	stub  string
	stubs serviceStubRefs
}

// pinSSHRoute resolves snap's TLS at mode ("" for the route's own) once,
// and takes a stub reference when a service is in effect: a conflict or a
// stub failure is refused here, before any dial.
func pinSSHRoute(snap config.RouteSnapshot, mode string, h config.TLSHost, stubs serviceStubRefs) (*sshPin, error) {
	eff, err := config.EffectiveSSHTLS(snap, mode, h)
	if err != nil {
		return nil, err
	}
	return sshPin{Snap: snap, TLS: eff, stubs: stubs}.ref()
}

// ref is a copy of p holding its own stub reference.
func (p sshPin) ref() (*sshPin, error) {
	if p.TLS.Service != "" {
		path, err := p.stubs.Acquire(p.TLS.Service)
		if err != nil {
			return nil, err
		}
		p.stub = path
	}
	return &p, nil
}

// release drops p's stub reference.
func (p *sshPin) release() {
	if p.TLS.Service != "" {
		p.stubs.Release(p.TLS.Service)
	}
}

// SSHRouteHold keeps an SSH owner's pinned route, and its stub, alive across
// Query > Reconnect: results take their own reference (Acquire), and the
// hold's own is released once however often Release is called.
type SSHRouteHold struct {
	pin  *sshPin
	once sync.Once
}

func holdSSHRoute(pin *sshPin) (*SSHRouteHold, error) {
	p, err := pin.ref()
	if err != nil {
		return nil, err
	}
	return &SSHRouteHold{pin: p}, nil
}

// HoldSSHRoute holds sc's pinned route, its stub included, for a
// replacement dialled after sc closes; nil for a direct connection.
func (sc *ServerConn) HoldSSHRoute() (*SSHRouteHold, error) {
	if sc.sshPin == nil {
		return nil, nil
	}
	return holdSSHRoute(sc.sshPin)
}

// Acquire is the held route with a reference of its own.
func (h *SSHRouteHold) Acquire() (*sshPin, error) { return h.pin.ref() }

// Release is nil-safe.
func (h *SSHRouteHold) Release() {
	if h != nil {
		h.once.Do(h.pin.release)
	}
}

// sshToOptions is ToOptions for an SSH route: ToOptions' fields, the read-only
// startup parameter, then the pinned TLS and service fills as ExtraKeywords.
// It reads no file and parses nothing. opts is validated again here, at
// dial.
func sshToOptions(opts config.Connection, role Role, pin *sshPin) (pgmo.ConnectionOptions, error) {
	if err := config.ValidateSSH(&opts); err != nil {
		return pgmo.ConnectionOptions{}, err
	}
	eff := pin.TLS
	if eff.RootCert == "system" && eff.Mode != string(pgmo.SSLModeVerifyFull) {
		return pgmo.ConnectionOptions{}, &config.SSHTLSConflictError{Source: eff.RootCertSource, Mode: eff.Mode}
	}
	base := role
	if role == RoleCLIRead {
		base = RoleCLI // readOnly parses the service file: its parameter alone
	}
	co, err := ToOptions(opts, base)
	if err != nil {
		return co, err
	}
	if role == RoleCLIRead {
		readOnlyParams(&co)
	}
	co.SSLMode, co.SSLRootCert = "", ""
	ek := map[string]string{
		"sslmode": eff.Mode, "sslrootcert": eff.RootCert, "sslcert": eff.ClientCert, "sslkey": eff.ClientKey,
	}
	if pin.stub != "" {
		ek["servicefile"] = pin.stub
	}
	set := setKeys(co)
	for k, v := range eff.Fill {
		if !set[sqltext.LowerASCII(k)] {
			ek[k] = v
		}
	}
	if co.Password == "" && eff.Password != nil {
		if pw := eff.Password.Value(); len(pw) > 0 {
			co.Password = string(pw)
		} else {
			ek["password"] = ""
		}
	}
	if eff.SSLPassword != nil {
		ek["sslpassword"] = string(eff.SSLPassword.Value())
	}
	if role == RoleCLIRead {
		tsa, ok := ek["target_session_attrs"]
		if !ok {
			tsa = os.Getenv("PGTARGETSESSIONATTRS")
		}
		switch tsa {
		case "read-write":
			co.TargetSessionAttrs = pgmo.TargetSessionPrimary
		case "read-only":
			co.TargetSessionAttrs = pgmo.TargetSessionStandby
		}
		if co.TargetSessionAttrs != "" {
			delete(ek, "target_session_attrs")
		}
	}
	co.ExtraKeywords = ek
	set = setKeys(co)
	for k := range ek {
		if set[sqltext.LowerASCII(k)] {
			return pgmo.ConnectionOptions{}, fmt.Errorf("internal error: SSH connection keyword %s set twice", k)
		}
	}
	return co, nil
}

// readOnlyParams is readOnly's startup parameter alone.
func readOnlyParams(co *pgmo.ConnectionOptions) {
	const setting = "default_transaction_read_only"
	params := map[string]string{setting: "on"}
	for k, v := range co.Params {
		if !strings.EqualFold(k, setting) {
			params[k] = v
		}
	}
	co.Params = params
}

// setKeys is the keywords, ASCII lower-case, of co's set fields and Params.
func setKeys(co pgmo.ConnectionOptions) map[string]bool {
	set := map[string]bool{
		"host": co.Host != "", "port": co.Port != 0, "dbname": co.Database != "", "database": co.Database != "",
		"user": co.User != "", "password": co.Password != "", "service": co.Service != "",
		"sslmode": co.SSLMode != "", "sslrootcert": co.SSLRootCert != "", "sslcert": co.SSLCert != "",
		"sslkey": co.SSLKey != "", "application_name": co.ApplicationName != "",
		"connect_timeout": co.ConnectTimeout != 0, "target_session_attrs": co.TargetSessionAttrs != "",
	}
	for k := range co.Params {
		set[sqltext.LowerASCII(k)] = true
	}
	return set
}

// SSHPasswordSource is PasswordSource for sc's SSH route, read from its
// pin, never the service file again: "the service file" when the pinned
// entry holds the password, else "PGPASSWORD" when that is set; "" when a
// password was typed, on a direct connection, and otherwise.
func (sc *ServerConn) SSHPasswordSource() string {
	switch {
	case sc.sshPin == nil || sc.Opts.Password != "":
		return ""
	case sc.sshPin.TLS.Password != nil:
		return "the service file"
	case os.Getenv("PGPASSWORD") != "":
		return "PGPASSWORD"
	}
	return ""
}
