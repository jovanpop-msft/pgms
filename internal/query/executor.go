// Package query runs a query window's SQL on its own PostgreSQL session:
// the script is split into statements (internal/sqltext, psql's ';' rule),
// each is sent on its own through the extended protocol, and every result
// set, command tag, notice and error lands in order (ARCHITECTURE.md § How a
// query runs).
//
// gossms's internal/query at 1613e24866d7 adapted: its Session/Result/
// Message/Progress shape carries over; what SQL Server needed (GO batches,
// TDS message streams, showplan capture, a pool's reset bit) does not.
package query

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/sqltext"
)

// Option adjusts one Execute call.
type Option func(*runOptions)

// runOptions is what the Options set.
type runOptions struct {
	progress *Progress
	origin   Origin
	maxRows  int
	// manualCommit is WithAutocommit(false).
	manualCommit bool
	// plan is the plan the run captures (plan.go).
	plan planMode
	// params are WithParams's, bound to the script's one statement.
	params []Param
	// customPlans plans an EXECUTE anew under EXPLAIN, never from the
	// session's cached generic plan (ExplainWhatIf).
	customPlans bool
	// verbose asks an EXPLAIN for schemas and qualified columns
	// (SuggestIndexes).
	verbose bool
}

// WithProgress reports the rows read into prog. Rows streamed to a RowSink
// count too.
func WithProgress(prog *Progress) Option {
	return func(o *runOptions) { o.progress = prog }
}

// Origin is where in the editor a script was taken from, so an error's
// position names the editor's line and column rather than the script's: an
// executed selection starts mid-buffer, and mid-line (Ctrl+Enter on a
// line's second statement, a block selection on every line).
type Origin struct {
	// Line is the 0-based editor line the script's first line is on.
	Line int

	// Cols[i] is the rune column of its editor line that the script's line
	// i starts at; a line past the end of Cols starts at column 0.
	Cols []int
}

// editorPos maps the script's 0-based line row and rune column col to the
// editor's 1-based line and 0-based column.
func (o Origin) editorPos(row, col int) (line, c int) {
	if row < len(o.Cols) {
		col += o.Cols[row]
	}
	return o.Line + row + 1, col
}

// WithOrigin says where in the editor the script was taken from (Origin);
// without it the script is the whole buffer.
func WithOrigin(o Origin) Option {
	return func(opts *runOptions) { opts.origin = o }
}

// WithMaxRows keeps at most n rows of each result set, retained in
// Result.Sets (marking a set that had more ResultSet.Truncated) or streamed
// to a RowSink (counted in Result.SinkSetsTruncated). n <= 0 means no cap.
//
// Reaching the cap stops reading and cancels the statement: no cursor, so a
// statement runs exactly as typed (docs/decisions.md § Results). The cancel
// is a cancel request, so the session survives. Inside a transaction block,
// which any cancel fails, the server is asked for no more rows than the cap
// instead (execCapped) and the transaction goes on. The script's later
// statements are not sent either way, as after an error.
func WithMaxRows(n int) Option {
	return func(o *runOptions) { o.maxRows = max(n, 0) }
}

// RowSink receives result rows as they are read instead of retaining them
// in Result.Sets, so Results To File is bounded by the file, not memory.
//
// BeginSet runs before a set's first row with its column names and type
// OIDs, EndSet after its last with the row count, for every set BeginSet was
// called for, a failed one included. A returned error stops the set's
// statement (cancelled) and the script, and is reported in Messages.
//
// Row's isNull parallels cells and marks SQL NULLs (text "NULL", as in a
// ResultSet). Both slices are reused for the next row: consume them before
// returning.
type RowSink interface {
	BeginSet(columns []string, oids []uint32) error
	Row(cells []string, isNull []bool) error
	EndSet(rows int) error
}

// readFailedBlock reports a read of pgMS's own that failed the user's open
// transaction despite its savepoint (guarded).
const readFailedBlock = "Reading the session's settings or column types failed the open transaction: ROLLBACK to continue."

// CancelledMessage ends the Messages of a cancelled run.
const CancelledMessage = "Query was cancelled by user."

// run is one Execute in progress: what its statements share.
type run struct {
	ctx  context.Context
	opts runOptions
	sink RowSink
	res  *Result

	// sets counts the result sets read, retained or streamed: the 1-based
	// number a Max fetch rows note names.
	sets int

	// plans are the statements explained so far (plan.go), and planCount
	// the plans they hold: rules can give a statement none, or several.
	plans     []planDoc
	planCount int

	// typeNames are the user types' names read so far (nameTypes).
	typeNames map[typeRef]string
}

// stmtOutcome is how runStatement left the script.
type stmtOutcome int

const (
	stmtDone   stmtOutcome = iota // completed: the script goes on
	stmtFailed                    // an error: the script stops
	stmtCut                       // stopped at Max fetch rows: the script stops
)

// Execute runs script's statements on the session in order. The first error
// stops the script (Result.Stopped): inside a transaction block PostgreSQL
// rejects every later statement anyway, and outside one, running on past a
// failure is how a half-applied script happens. Cancelling ctx sends the
// server a cancel request for the statement running (pgmo's
// UseCancelRequests), which fails with 57014 and leaves the session — and an
// open transaction, now failed — in place.
func (s *Session) Execute(ctx context.Context, script string, opts ...Option) *Result {
	return s.execute(ctx, script, nil, opts)
}

// ExecuteToSink is Execute streaming every row to sink: Result.Sets comes
// back empty and Result.RowsWritten totals the rows written.
func (s *Session) ExecuteToSink(ctx context.Context, script string, sink RowSink, opts ...Option) *Result {
	return s.execute(ctx, script, sink, opts)
}

func (s *Session) execute(ctx context.Context, script string, sink RowSink, opts []Option) *Result {
	s.busy.Lock()
	defer s.busy.Unlock()
	return s.executeHeld(ctx, script, sink, opts)
}

// executeHeld is execute for a caller holding busy.
func (s *Session) executeHeld(ctx context.Context, script string, sink RowSink, opts []Option) *Result {
	start := time.Now()
	r := &run{ctx: ctx, sink: sink, res: &Result{}}
	for _, opt := range opts {
		opt(&r.opts)
	}
	if sink != nil && r.opts.plan == planActual {
		r.opts.plan = planNone // rows go to the sink; EXPLAIN ANALYZE has none
	}
	res := r.res
	res.MaxRows = r.opts.maxRows
	defer func() { res.Elapsed = time.Since(start) }()

	if s.lost.Load() {
		res.addError(ErrSessionLost.Error())
		res.SessionLost = true
		return res
	}
	s.attach(res)
	defer s.detach()

	stmts := sqltext.SplitStatements(script)
	if len(r.opts.params) > 0 && len(stmts) != 1 {
		res.addError(errParamsNeedOneStatement.Error())
		return res
	}
	for i, st := range stmts {
		if ctx.Err() != nil {
			break
		}
		explain := r.opts.plan != planNone && Explainable(st.Text)
		if r.opts.plan == planEstimated && !explain {
			res.addNote(skipNote(i+1, st.Text))
			continue
		}
		if refusal := refused(st.Text); refusal != "" {
			res.addError(refusal)
			res.Stopped = i < len(stmts)-1
			break
		}
		res.Statements++
		sets := len(res.Sets)
		var out stmtOutcome
		if explain {
			out = s.explainStatement(r, i+1, st)
		} else {
			out = s.runStatement(r, st)
		}
		s.noteStatement(st.Text)
		s.keepEncoding(res)
		// Now, not after the run: a later statement may drop the type, or
		// roll back its creation.
		if !s.nameTypes(r, res.Sets[sets:]) {
			res.addError(readFailedBlock)
			out = stmtFailed
		}
		s.flushNotified()
		if out == stmtDone {
			continue
		}
		res.Stopped = i < len(stmts)-1
		if out == stmtCut && res.Stopped {
			res.addNote("The rest of the script was cancelled at Max fetch rows; its remaining statements did not run.")
		}
		break
	}
	if ctx.Err() != nil {
		res.addError(CancelledMessage)
	}
	res.PlanJSON = mergePlans(r.plans)
	pc := s.conn.PgConn()
	if pc.IsClosed() {
		s.lost.Store(true)
	}
	ran := TxStatus(pc.TxStatus())
	// Read back on every run but a failed transaction's: a script's own
	// SET changes them as the toolbar does.
	res.Settings, res.SettingsRead = s.readSettings()
	s.flushNotified()
	res.SessionLost = s.lost.Load()
	// After the reads, not before: they are guarded by a savepoint, but should
	// one fail the block all the same, closing the window would offer to commit
	// it.
	res.Tx = TxStatus(pc.TxStatus())
	if ran == TxActive && res.Tx == TxFailed && !res.SessionLost {
		res.addError(readFailedBlock)
	}
	return res
}

// runStatement sends st through the extended protocol, results in text
// format, and records its rows, its command tag or its error on r.res.
//
// The extended protocol takes one statement per Parse, which is what the
// splitter hands it; the simple protocol would accept "SELECT 1; SELECT 2"
// in one message, and pgx would merge their results.
//
// The statement runs under a context of its own, so a set stopped at Max
// fetch rows (or by a failing sink) cancels this statement alone: rr.Close
// then reads off what the server sent before the cancel landed. Inside a
// transaction block the server stops at Max fetch rows itself.
func (s *Session) runStatement(r *run, st sqltext.Statement) stmtOutcome {
	ctx, stop := context.WithCancel(r.ctx)
	defer stop()
	res := r.res
	if r.opts.manualCommit && TxStatus(s.conn.PgConn().TxStatus()) == TxIdle && !noBegin(st.Text) {
		// Autocommit off: the block psql opens, unannounced as psql's is.
		if _, err := s.conn.PgConn().Exec(ctx, "BEGIN").ReadAll(); err != nil {
			res.Messages = append(res.Messages, statementError(r.ctx, s.mapError(err), st, r.opts.origin)...)
			return stmtFailed
		}
	}
	values, oids := paramArgs(r.opts.params)
	var rr *pgconn.ResultReader
	capped := r.opts.maxRows > 0 && TxStatus(s.conn.PgConn().TxStatus()) == TxActive
	if capped {
		var done func()
		rr, done = s.execCapped(ctx, st.Text, values, oids, r.opts.maxRows)
		defer done()
	} else {
		rr = s.conn.PgConn().ExecParams(ctx, st.Text, values, oids, nil, nil)
	}
	cut := false
	var sinkErr error
	if fields := rr.FieldDescriptions(); len(fields) > 0 {
		r.sets++
		if r.sink != nil {
			var n int
			n, cut, sinkErr = s.streamSet(rr, fields, r)
			res.RowsWritten += n
			if cut {
				res.SinkSetsTruncated++
			}
		} else {
			set := s.readSet(rr, fields, r.opts)
			cut = set.Truncated
			res.Sets = append(res.Sets, set)
		}
	}
	if (cut && !capped) || sinkErr != nil {
		stop()
	}
	tag, err := rr.Close()
	switch {
	case sinkErr != nil:
		if cut {
			// The sink failed closing a set already stopped at the cap (its
			// last flush): still a cut one (gossms 8a3071a).
			r.noteCut()
		}
		res.Messages = append(res.Messages, Message{Text: sinkErr.Error(), IsError: true})
		return stmtFailed
	case err != nil && cut && r.ctx.Err() == nil && (pgmo.IsQueryCanceled(err) || errors.Is(err, context.Canceled)):
		// The cancel the cut asked for: not a failure.
	case err != nil:
		res.Messages = append(res.Messages, statementError(r.ctx, s.mapError(err), st, r.opts.origin)...)
		return stmtFailed
	case cut && capped:
		// Stopped by the row limit: the server sends no tag.
	default:
		res.Messages = append(res.Messages, Message{Text: tag.String(), Tag: tag.String()})
	}
	if cut {
		r.noteCut()
		return stmtCut
	}
	return stmtDone
}

// noteCut says in Messages that the set just read stopped at Max fetch rows.
func (r *run) noteCut() {
	r.res.addNote(fmt.Sprintf("Result set %d: only the first %d rows were fetched (Max fetch rows).", r.sets, r.opts.maxRows))
}

// describe is a set's column names, type OIDs and type modifiers, and the
// built-in types' names, "" for a user's (nameTypes).
func (s *Session) describe(fields []pgconn.FieldDescription) (names []string, oids []uint32, mods []int32, types []string) {
	n := len(fields)
	names, oids, mods, types = make([]string, n), make([]uint32, n), make([]int32, n), make([]string, n)
	for i, f := range fields {
		names[i] = f.Name
		oids[i] = f.DataTypeOID
		mods[i] = f.TypeModifier
		if types[i] = BuiltinTypeName(f.DataTypeOID); types[i] != "" {
			types[i] += builtinModifier(f.DataTypeOID, f.TypeModifier)
		}
	}
	return names, oids, mods, types
}

// readSet reads the rows of the statement rr is running into a ResultSet,
// each cell the server's text output, packed into a cellArena. A positive
// maxRows stops at that many rows: a further row marks the set Truncated and
// is left unread, for runStatement to cancel. A read that fails part-way
// keeps the rows before it; rr.Close reports the failure.
func (s *Session) readSet(rr *pgconn.ResultReader, fields []pgconn.FieldDescription, o runOptions) ResultSet {
	var rs ResultSet
	rs.Columns, rs.ColumnOIDs, rs.columnMods, rs.ColumnTypes = s.describe(fields)
	n := len(fields)
	a := &cellArena{}
	for rr.NextRow() {
		if o.maxRows > 0 && len(rs.Rows) == o.maxRows {
			rs.Truncated = true
			break
		}
		vals := rr.Values()
		row := a.row(n)
		for i := range min(n, len(vals)) {
			if vals[i] == nil {
				row[i] = "NULL"
				rs.MarkNull(len(rs.Rows), i)
				continue
			}
			row[i] = a.str(vals[i])
		}
		rs.Rows = append(rs.Rows, row)
		o.progress.AddRow()
	}
	return rs
}

// streamSet writes the rows of the statement rr is running to r.sink,
// retaining none, and returns the rows written. cut reports a set stopped at
// maxRows, as readSet's Truncated; err a sink failure, which leaves the rest
// unread for runStatement to cancel.
func (s *Session) streamSet(rr *pgconn.ResultReader, fields []pgconn.FieldDescription, r *run) (n int, cut bool, err error) {
	names, oids, _, _ := s.describe(fields)
	// Paired with BeginSet on every exit, so a failed set still closes;
	// EndSet's own error surfaces only when nothing else failed.
	defer func() {
		if endErr := r.sink.EndSet(n); endErr != nil && err == nil {
			err = endErr
		}
	}()
	if err = r.sink.BeginSet(names, oids); err != nil {
		return 0, false, err
	}
	row := make([]string, len(fields))
	isNull := make([]bool, len(fields))
	for rr.NextRow() {
		if r.opts.maxRows > 0 && n == r.opts.maxRows {
			return n, true, nil
		}
		vals := rr.Values()
		for i := range row {
			if i >= len(vals) || vals[i] == nil {
				row[i], isNull[i] = "NULL", true
				continue
			}
			row[i], isNull[i] = string(vals[i]), false
		}
		if err = r.sink.Row(row, isNull); err != nil {
			return n, false, err
		}
		n++
		r.opts.progress.AddRow()
	}
	return n, false, nil
}

// statementError is the Messages entries for err, which ended statement st:
// the server's error worded as psql words it, or for a failure of the
// connection itself its text. A cancel the caller asked for adds nothing of
// its own here; Execute closes the run with CancelledMessage.
func statementError(ctx context.Context, err error, st sqltext.Statement, origin Origin) []Message {
	if pe, ok := errors.AsType[*pgconn.PgError](err); ok {
		return []Message{errorMessage(pe, st, origin)}
	}
	if ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || pgmo.IsQueryCanceled(err)) {
		return nil
	}
	return []Message{{Text: err.Error(), IsError: true}}
}

// refused is why a statement is not sent, "" to send it. COPY … FROM STDIN
// and TO STDOUT would start the copy sub-protocol, which needs a file to
// stream to or from that the editor does not have; a psql meta-command
// (\d, \i) is psql's, not SQL, and the server would only answer it with a
// syntax error. The server takes either word in either direction, and only
// there: a table or column may be named stdin.
func refused(text string) string {
	buf := []rune(text)
	var st sqltext.State
	first := true
	isCopy, target := false, false // target: the next token is what COPY reads or writes
	depth := 0
	for i := 0; ; {
		var t sqltext.Token
		t, st = sqltext.Next(buf, i, len(buf), st)
		if t.Kind == sqltext.KindEnd {
			return ""
		}
		i = t.End
		if t.Kind == sqltext.KindNewline || t.Kind == sqltext.KindComment {
			continue
		}
		word := func(w string) bool {
			return t.Kind == sqltext.KindWord && sqltext.WordIs(buf[t.Start:t.End], w)
		}
		switch {
		case first && t.Kind == sqltext.KindPunct && buf[t.Start] == '\\':
			return "psql meta-commands such as \\d or \\i are not SQL: pgMS sends SQL statements only."
		case first:
			isCopy = word("COPY")
		case target:
			if word("STDIN") || word("STDOUT") {
				return "COPY … FROM STDIN and COPY … TO STDOUT are not supported in the query editor: " +
					"use COPY with a server-side file, or psql's \\copy."
			}
			return "" // a file or a program
		case t.Kind == sqltext.KindPunct && buf[t.Start] == '(':
			depth++
		case t.Kind == sqltext.KindPunct && buf[t.Start] == ')':
			depth--
		default:
			target = isCopy && depth == 0 && (word("FROM") || word("TO"))
		}
		first = false
	}
}
