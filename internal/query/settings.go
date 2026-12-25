package query

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/radix29/pgmo/pgsql"
)

// settings.go is the session settings a query window's toolbar shows and
// sets (P9.8): search_path and statement_timeout, read back from the server
// after every run, since a script's own SET changes them too.

// Settings is what the query window's toolbar shows of its session's
// configuration, as the server reports it.
type Settings struct {
	// SearchPath is current_setting('search_path'), as written ("$user",
	// public).
	SearchPath string

	// StatementTimeout is current_setting('statement_timeout'): "0" for
	// none, otherwise the server's rendering ("30s", "1min").
	StatementTimeout string

	// Schemas is current_schemas(true): the path names resolve through,
	// $user expanded, schemas that do not exist dropped and the implicit
	// pg_catalog (and pg_temp, once the session has one) where the server
	// puts them. IntelliSense resolves the window's bare names through it.
	Schemas []string

	// TempRelations is the session's own temporary relations: its catalog
	// snapshot, read on another connection, cannot know them.
	TempRelations []string
}

// Setting names Set accepts.
const (
	SettingSearchPath       = "search_path"
	SettingStatementTimeout = "statement_timeout"
)

// settingsQuery reads Settings. Schema-qualified, so a search_path the user
// set cannot redirect it (docs/db-rules.md). pg_my_temp_schema() <> 0 spares a
// session without temporary objects the scan of pg_class.
const settingsQuery = "SELECT pg_catalog.current_setting('search_path'), " +
	"pg_catalog.current_setting('statement_timeout'), pg_catalog.current_schemas(true), " +
	"ARRAY(SELECT c.relname::pg_catalog.text FROM pg_catalog.pg_class c " +
	"WHERE pg_catalog.pg_my_temp_schema() OPERATOR(pg_catalog.<>) 0::pg_catalog.oid " +
	"AND c.relnamespace OPERATOR(pg_catalog.=) pg_catalog.pg_my_temp_schema())"

// dests is where settingsQuery's columns go, in its order.
func (st *Settings) dests() []any {
	return []any{&st.SearchPath, &st.StatementTimeout, &st.Schemas, &st.TempRelations}
}

// unprepared is how pgMS's own queries run on the session: pgx would otherwise
// keep each prepared, which a script's DISCARD ALL or DEALLOCATE ALL drops
// behind its back, failing the next read, and its pg_prepared_statements lists.
const unprepared = pgx.QueryExecModeExec

// settingsTimeout bounds a settings read or write: they touch no table.
const settingsTimeout = 10 * time.Second

// ErrTransactionOpen is Set's refusal inside a transaction block: a failed
// value would fail the user's transaction, and a ROLLBACK would quietly undo
// the setting the toolbar shows.
var ErrTransactionOpen = errors.New("a transaction is open: commit or roll it back first")

// readSettings reads Settings on the session's connection; the caller holds
// busy. A session in a failed transaction answers nothing but ROLLBACK, so
// it is not asked (ok false), nor is a lost one.
//
// Inside a transaction block that has not run a query yet the full read would
// be its first: SET TRANSACTION would then be refused, and a REPEATABLE READ
// block's snapshot taken before the user asked for one. It is told by SHOW,
// which takes none (showSettings).
func (s *Session) readSettings() (st Settings, ok bool) {
	tx := TxStatus(s.conn.PgConn().TxStatus())
	if s.lost.Load() || tx == TxFailed {
		return Settings{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), settingsTimeout)
	defer cancel()
	err := s.guarded(func() (err error) {
		if tx == TxActive && !s.queried {
			st, err = s.showSettings(ctx)
			return err
		}
		return s.conn.QueryRow(ctx, settingsQuery, unprepared).Scan(st.dests()...)
	})
	if s.conn.PgConn().IsClosed() {
		s.lost.Store(true)
		return Settings{}, false
	}
	if err != nil {
		return Settings{}, false
	}
	s.last = st
	return st, true
}

// showSettings is Settings as SHOW gives them. The schemas and temporary
// relations need a query, so they are the last read's, the schemas only while
// search_path is the one they were read with.
func (s *Session) showSettings(ctx context.Context) (Settings, error) {
	res, err := s.conn.PgConn().Exec(ctx, "SHOW search_path; SHOW statement_timeout").ReadAll()
	if err != nil {
		return Settings{}, err
	}
	if len(res) != 2 || len(res[0].Rows) != 1 || len(res[1].Rows) != 1 {
		return Settings{}, errors.New("SHOW answered no row")
	}
	st := Settings{SearchPath: string(res[0].Rows[0][0]), StatementTimeout: string(res[1].Rows[0][0]),
		TempRelations: s.last.TempRelations}
	if st.SearchPath == s.last.SearchPath {
		st.Schemas = s.last.Schemas
	}
	return st, nil
}

// guarded runs read, a statement of pgMS's own, under a savepoint inside a
// transaction block: its failure (the user's statement_timeout, a cancel
// landing late) must not fail the user's transaction. Outside one it just
// runs. The error is read's, or the savepoint's, without which read is not
// run. A released savepoint takes no snapshot and leaves SET TRANSACTION
// allowed.
func (s *Session) guarded(read func() error) error {
	pc := s.conn.PgConn()
	if TxStatus(pc.TxStatus()) != TxActive {
		return read()
	}
	ctx, cancel := context.WithTimeout(context.Background(), settingsTimeout)
	defer cancel()
	exec := func(sql string) error {
		_, err := pc.Exec(ctx, sql).ReadAll()
		return err
	}
	if err := exec("SAVEPOINT pgms_read"); err != nil {
		return err
	}
	err := read()
	if TxStatus(pc.TxStatus()) == TxFailed && exec("ROLLBACK TO SAVEPOINT pgms_read") != nil {
		return err
	}
	// A failure here is the transaction's status to report.
	_ = exec("RELEASE SAVEPOINT pgms_read")
	return err
}

// clientEncoding is the setting saying what the bytes the session sends and
// reads mean.
const clientEncoding = "client_encoding"

// keepEncoding puts client_encoding back where the statement just run changed
// it, as every pg_dump script of a database in another encoding does, and says
// so in res. pgMS sends the editor's text and reads results in the encoding the
// session was opened with whatever the setting: under another one the server
// would store an é as two characters. In a failed transaction there is nothing
// to put back, its end undoing the change.
func (s *Session) keepEncoding(res *Result) {
	pc := s.conn.PgConn()
	if s.encoding == "" || pc.IsClosed() || pc.ParameterStatus(clientEncoding) == s.encoding || TxStatus(pc.TxStatus()) == TxFailed {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), settingsTimeout)
	defer cancel()
	set := "SET " + clientEncoding + " = " + pgsql.QuoteLiteral(s.encoding)
	if _, err := pc.Exec(ctx, set).ReadAll(); err != nil {
		res.addError("client_encoding could not be put back to " + s.encoding + ": " + err.Error())
		return
	}
	res.addNote("client_encoding stays " + s.encoding + ", the encoding pgMS sends and reads text in.")
}

// noteStatement keeps queried after text, a statement the run sent: whether
// the open transaction block has taken its first snapshot.
func (s *Session) noteStatement(text string) {
	if TxStatus(s.conn.PgConn().TxStatus()) == TxIdle {
		s.queried = false
		return
	}
	w := leadingWords(text, 3)
	if len(w) == 0 {
		s.queried = true // "(SELECT …)"
		return
	}
	switch w[0] {
	case "commit", "end", "abort":
		s.queried = false // AND CHAIN: a new block
	case "rollback":
		if !slices.Contains(w, "to") {
			s.queried = false
		}
	// The statements the server runs without a snapshot.
	case "begin", "start", "set", "show", "reset", "lock", "savepoint", "release",
		"fetch", "move", "listen", "notify", "unlisten", "checkpoint":
	default:
		s.queried = true
	}
}

// Set changes the session-level setting name (SettingSearchPath or
// SettingStatementTimeout) to value, as SET does, through
// set_config($1, $2, false) — a bound value, no quoting — and returns the
// settings as they then are. The server validates value: a bad one is its
// error, and changes nothing. Refused with ErrTransactionOpen inside a
// transaction block.
func (s *Session) Set(ctx context.Context, name, value string) (Settings, error) {
	s.busy.Lock()
	defer s.busy.Unlock()
	if s.lost.Load() {
		return Settings{}, ErrSessionLost
	}
	if TxStatus(s.conn.PgConn().TxStatus()).Open() {
		return Settings{}, ErrTransactionOpen
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, settingsTimeout)
		defer cancel()
	}
	var applied string
	err := s.conn.QueryRow(ctx, "SELECT pg_catalog.set_config($1, $2, false)", unprepared, name, value).Scan(&applied)
	if s.conn.PgConn().IsClosed() {
		s.lost.Store(true)
	}
	if err != nil {
		return Settings{}, err
	}
	st, ok := s.readSettings()
	if !ok {
		return Settings{}, ErrSessionLost
	}
	return st, nil
}

// Settings reads the session's settings now; ok false when the session is
// lost or its transaction failed. Not while a run is in flight.
func (s *Session) Settings() (Settings, bool) {
	s.busy.Lock()
	defer s.busy.Unlock()
	return s.readSettings()
}
