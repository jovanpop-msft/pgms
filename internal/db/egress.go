package db

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// RouteKind is how an operation reached its server, which decides how much
// of a driver, network or tunnel error's text may be shown (D158): a direct
// connection shows it as it is, one through an SSH tunnel only pgMS's own
// text, since that text may carry what the user cannot see on the far side.
type RouteKind int

const (
	RouteDirect RouteKind = iota
	RouteSSH
)

// The fixed texts of ErrText's classes.
const (
	pgErrorText = "The server refused the request"
	failedText  = "The operation failed."
)

// ErrText is err as route may show it: err.Error() on a direct route; on
// SSH, an SSH error's own text, the server error's class with its SQLSTATE,
// or a fixed text — never err's own text.
func ErrText(route RouteKind, err error) string {
	if route == RouteDirect {
		return err.Error()
	}
	if s, ok := sshSafeText(err); ok {
		return s
	}
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok {
		if sqlstatePattern.MatchString(pe.Code) {
			return pgErrorText + " (SQLSTATE " + pe.Code + ")"
		}
		return pgErrorText + "."
	}
	return failedText
}

// RenderedError is an error shown as ErrText renders it, its cause kept for
// errors.Is and errors.As.
type RenderedError struct {
	text  string
	cause error
}

func (e *RenderedError) Error() string { return e.text }

func (e *RenderedError) Unwrap() error { return e.cause }

// As finds a server error anywhere in the cause only as safePgError keeps
// it, so errors.As never reaches the server's own fields.
func (e *RenderedError) As(target any) bool {
	p, ok := target.(**pgconn.PgError)
	if !ok {
		return false
	}
	pe, ok := errors.AsType[*pgconn.PgError](e.cause)
	if ok {
		*p = safePgError(pe, e.text)
	}
	return ok
}

// Format writes the rendered text for every verb, so no verb reaches the
// cause's text.
func (e *RenderedError) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, e.text) }

// Rendered is err as route may show it: err itself on a direct route, a
// *RenderedError on SSH; nil stays nil, and an error already
// rendered is returned as it is.
func Rendered(route RouteKind, err error) error {
	if err == nil || route == RouteDirect {
		return err
	}
	if _, ok := err.(*RenderedError); ok {
		return err
	}
	return &RenderedError{text: ErrText(route, err), cause: err}
}

// MapDriverError is a driver, network or tunnel error as an SSH route shows
// it (D158, D160), installed as pgmo's error mapper: Rendered on RouteSSH.
// A statement's server error, which pgx returns bare, and the bare context
// and no-rows sentinels carry nothing of the route and pass as they are; a
// server error inside a connect error, a startup's or a login's, may name
// the bastion and is rendered, errors.As finding only its SQLSTATE and
// severity (RenderedError.As).
func MapDriverError(err error) error {
	switch err {
	case nil, context.Canceled, context.DeadlineExceeded, pgx.ErrNoRows:
		return err
	}
	if _, ok := err.(*pgconn.PgError); ok {
		return err
	}
	// A statement's prepare failure is the server's error under pgconn's
	// PrepareError (also inside pgx's own wrappers, as CopyFrom's): a
	// runtime error, unless a connect error holds it (an AfterConnect's).
	if pe, ok := errors.AsType[*pgconn.PrepareError](err); ok {
		if _, ok := pe.Unwrap().(*pgconn.PgError); ok && !errors.As(err, new(*pgconn.ConnectError)) {
			return err
		}
	}
	return Rendered(RouteSSH, err)
}

// safePgError is pe with only what classifies it, its SQLSTATE and
// severity, and text as its message.
func safePgError(pe *pgconn.PgError, text string) *pgconn.PgError {
	safe := &pgconn.PgError{Message: text}
	if sqlstatePattern.MatchString(pe.Code) {
		safe.Code = pe.Code
	}
	for _, s := range []string{pe.SeverityUnlocalized, pe.Severity} {
		if knownSeverity(s) {
			safe.Severity, safe.SeverityUnlocalized = s, s
			break
		}
	}
	return safe
}

// knownSeverity is whether s is an error severity a server sends, the
// SSH allowlist (FR-103).
func knownSeverity(s string) bool {
	switch s {
	case "ERROR", "FATAL", "PANIC":
		return true
	}
	return false
}
