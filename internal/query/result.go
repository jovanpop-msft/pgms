package query

import (
	"slices"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// ResultSet is the rows one statement returned: a SELECT's, a RETURNING
// clause's, a SHOW's, an EXPLAIN's.
type ResultSet struct {
	Columns []string
	Rows    [][]string

	// ColumnOIDs is each column's type OID, parallel to Columns; ColumnTypes
	// its name with its modifier: pg_type's for a built-in type ("int4",
	// "numeric(10,2)"), format_type's for any other (an enum, a composite, an
	// extension's; qualified when the session's search_path does not find
	// it), "" when it could not be read.
	// Cells are the server's text output for every type; the OID decides
	// alignment, Show Value and export typing (coltype.go).
	ColumnOIDs  []uint32
	ColumnTypes []string

	// columnMods is each column's type modifier as the server sent it, -1
	// for none (nameTypes).
	columnMods []int32

	// Truncated reports that the statement had more rows than WithMaxRows
	// allowed: Rows holds the first max, and the statement was stopped.
	Truncated bool

	// nulls marks the cells holding a SQL NULL, one bit per cell in row-major
	// order (row*len(Columns)+col). A NULL's text is "NULL", so the text alone
	// cannot tell it from the string 'NULL'. Grown only to the last NULL.
	nulls []uint64
}

// MarkNull records that cell (row, col) holds a SQL NULL.
func (rs *ResultSet) MarkNull(row, col int) {
	bit := row*len(rs.Columns) + col
	if w := bit / 64; w >= len(rs.nulls) {
		rs.nulls = append(rs.nulls, make([]uint64, w+1-len(rs.nulls))...)
	}
	rs.nulls[bit/64] |= 1 << (bit % 64)
}

// IsNull reports whether cell (row, col) holds a SQL NULL; false for a cell
// outside the set. With Len and Row it makes a ResultSet a controls.RowSource
// and controls.NullSource.
func (rs ResultSet) IsNull(row, col int) bool {
	if row < 0 || col < 0 || col >= len(rs.Columns) {
		return false
	}
	bit := row*len(rs.Columns) + col
	return bit/64 < len(rs.nulls) && rs.nulls[bit/64]&(1<<(bit%64)) != 0
}

// Len returns the number of rows.
func (rs ResultSet) Len() int { return len(rs.Rows) }

// Row returns row i's cells.
func (rs ResultSet) Row(i int) []string { return rs.Rows[i] }

// Message is one entry of the Messages pane: a statement's command tag, a
// notice, a notification, an error, or pgMS's own note. Text may span lines (an error's
// DETAIL, HINT, CONTEXT).
type Message struct {
	Text    string
	IsError bool

	// Line is the 1-based editor line an error's position points at, 0 when
	// it has none (no position, an error inside a function body, or one not
	// from a statement of the script). Col is the 0-based rune column on it.
	Line, Col int

	// Err is the server's error, Notice the server's notice; nil on every
	// other message.
	Err    *pgconn.PgError
	Notice *pgconn.Notice

	// Tag is the command tag ("INSERT 0 5", "SELECT 3", "CREATE TABLE") on a
	// statement's completion message, "" on every other.
	Tag string
}

// Severity is the server's severity of an error or notice, untranslated
// (ERROR, FATAL, PANIC, WARNING, NOTICE, INFO, LOG, DEBUG) whatever the
// session's lc_messages, so it can be matched; "ERROR" for an error that is
// not the server's (a lost connection), "" for a command tag, a notification or
// pgMS's own note.
func (m Message) Severity() string {
	switch {
	case m.Err != nil:
		return severityOf(m.Err.SeverityUnlocalized, m.Err.Severity)
	case m.Notice != nil:
		return severityOf(m.Notice.SeverityUnlocalized, m.Notice.Severity)
	case m.IsError:
		return "ERROR"
	}
	return ""
}

// severityOf is the untranslated severity, falling back to the localized
// one from a server before 9.6, which sends only that.
func severityOf(unlocalized, localized string) string {
	if unlocalized != "" {
		return unlocalized
	}
	return localized
}

// TxStatus is the session's transaction state as the server last reported
// it (ReadyForQuery): docs/ui-rules.md, transaction state is shown, never
// guessed.
type TxStatus byte

const (
	TxIdle   TxStatus = 'I' // not in a transaction block
	TxActive TxStatus = 'T' // in a transaction block
	TxFailed TxStatus = 'E' // in a failed transaction block: ROLLBACK to go on
)

// String is the state as the status bar words it.
func (t TxStatus) String() string {
	switch t {
	case TxActive:
		return "in transaction"
	case TxFailed:
		return "in failed transaction"
	case TxIdle:
		return "idle"
	}
	return "unknown"
}

// Open reports whether a transaction block is open, failed or not: what
// ending the session would roll back.
func (t TxStatus) Open() bool { return t == TxActive || t == TxFailed }

// Result is everything one Execute produced.
type Result struct {
	Sets     []ResultSet
	Messages []Message
	Elapsed  time.Duration

	// Statements counts the statements sent; a refused one (COPY … STDIN, a
	// psql meta-command) is not.
	Statements int

	// Stopped reports that an error, or a set cut at Max fetch rows, ended
	// the script before its last statement: PostgreSQL rejects everything
	// after an error inside a transaction block, and psql's ON_ERROR_STOP is
	// the habit.
	Stopped bool

	// Tx is the session's transaction state after the run, cancelled runs
	// included.
	Tx TxStatus

	// Settings is the session's settings after the run; SettingsRead is
	// false when they could not be read (a failed transaction answers only
	// ROLLBACK, a lost session nothing), and the last known stand.
	Settings     Settings
	SettingsRead bool

	// MaxRows is the WithMaxRows cap the run used, 0 for none.
	MaxRows int

	// RowsWritten totals the rows handed to a RowSink (ExecuteToSink), and
	// SinkSetsTruncated counts the sets streamed there that WithMaxRows cut
	// short; the retaining path marks ResultSet.Truncated instead.
	RowsWritten       int
	SinkSetsTruncated int

	// PlanJSON is the run's plans as one EXPLAIN (FORMAT JSON) document:
	// the entries of each statement explained (ExplainEstimated,
	// WithActualPlan), in script order, each plan with its "Query Text": one
	// a statement, unless rules rewrite it. nil when there is no plan.
	PlanJSON []byte

	// SessionLost reports that the run's session is gone (the connection
	// broke, the backend was terminated), taking its temporary tables,
	// settings and transaction with it; later runs fail at once.
	SessionLost bool
}

// TotalRows sums the row counts of all result sets.
func (r *Result) TotalRows() int {
	n := 0
	for _, s := range r.Sets {
		n += len(s.Rows)
	}
	return n
}

// HasErrors reports whether any message is an error.
func (r *Result) HasErrors() bool { return slices.ContainsFunc(r.Messages, isError) }

// isError reports whether m is an error message.
func isError(m Message) bool { return m.IsError }

func (r *Result) addError(s string) { r.Messages = append(r.Messages, Message{Text: s, IsError: true}) }

func (r *Result) addNote(s string) { r.Messages = append(r.Messages, Message{Text: s}) }

// Progress is a live row counter for a running script: the executor bumps it
// per row read so a caller can show progress before the Result arrives.
// Read from another goroutine, hence atomic. The zero value is ready; every
// method is nil-safe.
type Progress struct {
	rows atomic.Int64
}

// Rows reports the rows read so far across every result set. Safe while
// running.
func (p *Progress) Rows() int {
	if p == nil {
		return 0
	}
	return int(p.rows.Load())
}

// AddRow counts one row. Exported so tests can advance a Progress without a
// server.
func (p *Progress) AddRow() {
	if p != nil {
		p.rows.Add(1)
	}
}
