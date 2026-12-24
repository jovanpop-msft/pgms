package cmd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"

	"github.com/radix29/pgmo"

	"github.com/radix29/pgms/internal/cli/connect"
	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/spec"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/query"
)

// profileOption is --profile, the saved connection a command connects
// through; the connection options override its values.
func profileOption() spec.Option {
	return spec.Option{Name: optProfile, Short: "p", Type: spec.TypeString, Env: "PGMS_PROFILE",
		Help: "Saved connection profile (pgms profile list); connection options override its values"}
}

// ConnectOptions is --profile and the connection options: what every command
// that connects takes.
func ConnectOptions() []spec.Option {
	return append([]spec.Option{profileOption()}, connect.Options()...)
}

// dial resolves and opens the connection inv asks for through profile (empty
// ad hoc) in cfg. res's header names the target from the start, so a failure
// says where it failed; once connected, it names the server and database the
// connection reached. readOnly starts its sessions read-only.
func (d Deps) dial(ctx context.Context, inv *spec.Invocation, cfg *config.Config, profile string, readOnly bool, res *output.Result) (*connect.Target, *db.ServerConn, error) {
	t, err := connect.Resolve(inv, cfg, profile)
	if err != nil {
		return nil, nil, err
	}
	t.ReadOnly = readOnly
	res.Server, res.Database = connect.Address(t.Conn), t.Conn.Database
	if t.SavedPasswordDropped {
		res.Warnings = append(res.Warnings,
			"The profile's saved password was not sent: an override changed the host, port, role, service or TLS.")
	}
	sc, err := connect.Open(ctx, t, d.Connect)
	if err != nil {
		return nil, nil, err
	}
	res.Server, res.Database = sc.Address(), sc.Server.CurrentDatabase()
	if inv.Audit.Login == "" {
		// The role libpq's chain resolved (a service's, PGUSER, the OS user).
		inv.Audit.Login = sc.User()
	}
	return t, sc, nil
}

// connectServer resolves inv's profile and connects: what a read command
// that needs only the server does first. res's header names the target.
func (d Deps) connectServer(ctx context.Context, inv *spec.Invocation, res *output.Result) (*db.ServerConn, error) {
	cfg, profile, _, err := d.profileCeiling(inv)
	if err != nil {
		return nil, err
	}
	_, sc, err := d.dial(ctx, inv, cfg, profile, false, res)
	return sc, err
}

// readError maps a pgmo read's failure to the envelope's code: NOT_FOUND for
// pgmo's ErrNotFound, PERMISSION_DENIED when the server says the role lacks
// a privilege or pgmo that a definition is hidden from it, UNSUPPORTED for a
// request pgmo or the server's version has no form for, SQL_ERROR for any
// other server error, CONNECTION_FAILED for a broken connection,
// GENERAL_ERROR otherwise. An *output.Error passes through.
func readError(err error) *output.Error {
	if e, ok := errors.AsType[*output.Error](err); ok {
		return e
	}
	msg := err.Error()
	switch {
	case errors.Is(err, pgmo.ErrNotFound):
		return output.NewError(output.CodeNotFound, msg, "")
	case errors.Is(err, pgmo.ErrDefinitionHidden):
		// Checked before ErrUnsupported, which it also wraps: a privilege
		// (or a superuser) answers it, not another server.
		return output.NewError(output.CodePermissionDenied, msg,
			"The role may not see what this read needs (the message names it). Use a role that may, or a superuser.")
	case errors.Is(err, pgmo.ErrUnsupported), errors.Is(err, pgmo.ErrUnsupportedVersion):
		return output.NewError(output.CodeUnsupported, msg, "")
	case errors.Is(err, pgmo.ErrInvalidRequest):
		// Refused before anything was sent: the call asked for what cannot be.
		return usageError(msg, "")
	}
	if pe, ok := pgmo.AsPgError(err); ok {
		e := sqlError(query.Message{Err: pe})
		if e.Code == output.CodePermissionDenied {
			// sqlError's hint is query run's, about a script.
			e.Hint = "The role lacks a privilege this read needs: the message names the object. " +
				"Use a role that has it, or have it granted."
		}
		return e
	}
	if _, ok := errors.AsType[net.Error](err); ok {
		return output.NewError(output.CodeConnectionFailed, msg, "")
	}
	return output.NewError(output.CodeGeneralError, msg, "")
}

// readOnlyViolation is read_only_sql_transaction.
const readOnlyViolation = "25006"

// hintReadOnly gives the errors of a read-only session's refused writes hint,
// which says why the session was read-only: the server's error does not.
func hintReadOnly(res *output.Result, hint string) {
	for _, e := range res.Errors {
		if e.SQL != nil && e.SQL.SQLState == readOnlyViolation {
			e.Hint = hint
		}
	}
}

// noteTarget records in the audit facts where the call connects, read
// without connecting, so a refused call's line names it too.
func noteTarget(inv *spec.Invocation, cfg *config.Config, profile string) {
	inv.Audit.Profile = profile
	inv.Audit.Server, inv.Audit.Database, inv.Audit.Login = connect.Describe(inv, cfg, profile)
}

// checkAudit is the audit log's check before a change (docs/cli.md § Audit
// log): a log that cannot be written refuses the call, since the guardrail
// is not optional. Nil when it can, or when there is no log (tests).
func checkAudit(inv *spec.Invocation) error {
	if inv.Audit.Check == nil {
		return nil
	}
	if err := inv.Audit.Check(); err != nil {
		return output.NewError(output.CodeGeneralError, "the audit log cannot be written: "+err.Error(),
			"Nothing was changed: every change is recorded in the audit log first. Make the file (or its directory) writable.")
	}
	return nil
}

// writableFile is the path option opt names, checked as --out-file is: not
// empty, not a directory, and not an existing file unless --force. "" when
// opt is not given.
func writableFile(inv *spec.Invocation, opt string) (string, error) {
	if !inv.Given[opt] {
		return "", nil
	}
	path := inv.Values[opt].(string)
	if path == "" {
		return "", usageError("--"+opt+": empty path", "")
	}
	if fi, err := os.Stat(path); err == nil {
		if fi.IsDir() {
			return "", usageError(fmt.Sprintf("--%s %s: is a directory", opt, path), "")
		}
		if force, _ := inv.Values[optForce].(bool); !force {
			return "", usageError(fmt.Sprintf("--%s %s: the file exists", opt, path),
				"Add --force to replace it, or choose another path.")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", usageError(fmt.Sprintf("--%s %s: %v", opt, path, err), "")
	}
	return path, nil
}
