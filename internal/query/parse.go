package query

// parse.go is the syntax check: the nearest PostgreSQL has to SQL Server's
// SET PARSEONLY, which gossms's query parse ran under. PostgreSQL has no
// such mode, so each statement goes to the server as the extended
// protocol's Parse message (with Describe) and is never bound or executed
// (docs/decisions.md § Command line: query parse and plans).

import (
	"context"
	"time"

	"github.com/radix29/pgms/internal/sqltext"
)

// Parse checks each statement of script on the server without running any
// of them: the server parses it and, for a statement it plans (SELECT,
// INSERT, UPDATE, DELETE, MERGE, VALUES, and the query inside EXPLAIN,
// CREATE TABLE … AS, DECLARE and CALL), also resolves its names and types,
// as PREPARE does. A utility statement (CREATE, ALTER, SET, …) is checked
// for syntax alone. Every statement is checked, so every error is reported
// in one call; a statement Execute would refuse (a psql meta-command, COPY
// … STDIN) is reported as refused. Result.Statements counts the statements
// the server checked. Its errors name the editor's lines as Execute's do
// (WithOrigin); the other Options do not apply.
func (s *Session) Parse(ctx context.Context, script string, opts ...Option) *Result {
	start := time.Now()
	var o runOptions
	for _, opt := range opts {
		opt(&o)
	}
	res := &Result{}
	defer func() { res.Elapsed = time.Since(start) }()

	s.busy.Lock()
	defer s.busy.Unlock()
	if s.lost.Load() {
		res.addError(ErrSessionLost.Error())
		res.SessionLost = true
		return res
	}
	s.attach(res)
	defer s.detach()

	pc := s.conn.PgConn()
	for _, st := range sqltext.SplitStatements(script) {
		if ctx.Err() != nil {
			break
		}
		if refusal := refused(st.Text); refusal != "" {
			res.addError(refusal)
			continue
		}
		res.Statements++
		// The unnamed statement: nothing is left prepared on the session.
		if _, err := pc.Prepare(ctx, "", st.Text, nil); err != nil {
			res.Messages = append(res.Messages, statementError(ctx, s.mapError(err), st, o.origin)...)
			if pc.IsClosed() {
				break
			}
		}
	}
	if ctx.Err() != nil {
		res.addError(CancelledMessage)
	}
	if pc.IsClosed() {
		s.lost.Store(true)
	}
	res.Tx = TxStatus(pc.TxStatus())
	res.SessionLost = s.lost.Load()
	return res
}
