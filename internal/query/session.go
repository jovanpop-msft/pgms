package query

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/pgmo"
)

// Session is one PostgreSQL session held for as long as its owner wants:
// what a query window runs on. Its settings (SET), temporary tables,
// prepared statements and open transaction persist between runs, as a goSSMS
// query session's do.
//
// It is a connection of its own, opened by pgmo's Server.OpenSession, never
// one of a pool's: a pool's connections cannot route notices to one window,
// and a pool would hand the next run another backend (docs/db-rules.md
// § Query execution).
//
// One run at a time; the owner must not overlap runs. Close is safe from any
// goroutine.
type Session struct {
	conn     *pgx.Conn
	pid      uint32
	database string
	// encoding is the client_encoding the session was opened with, which
	// keepEncoding holds it to.
	encoding string
	// version is the server's, for the EXPLAIN options it may take.
	version pgmo.ServerVersion
	// mapErr is the server's error mapper (pgmo.Server.MapError), which
	// keeps a tunnel's network and driver errors out of the messages.
	mapErr func(error) error

	// mu guards sink, pending and notified, which the notice and
	// notification handlers write on the goroutine reading the connection.
	mu sync.Mutex
	// sink is the run in progress, whose Messages a notice joins; nil
	// between runs.
	sink *Result
	// pending holds notices and notifications that arrived between runs
	// (during EndTransaction, Set or Close), for the next run's Messages to
	// lead with.
	pending []Message
	// notified holds the notifications read during the run in progress, until
	// flushNotified puts them after the statement they were read with.
	notified []Message

	// lost is set once the session is known unusable. Atomic because Close
	// can run on another goroutine.
	lost atomic.Bool

	// busy is held by a run and by EndTransaction for as long as they use
	// conn, and by Close, which so waits for them: a pgx.Conn is not safe
	// for concurrent use.
	busy sync.Mutex

	// queried is set once the open transaction block has run a statement
	// that takes a snapshot, and last is the last Settings read; both under
	// busy.
	queried bool
	last    Settings
}

// SessionState is what a query window shows of its session.
type SessionState struct {
	// Database is current_database(): fixed for the session's life, as
	// PostgreSQL has no USE.
	Database string

	// PID is the backend's process id, pg_stat_activity.pid.
	PID uint32

	// Tx is the transaction state.
	Tx TxStatus

	// Settings is what Open read of the session's settings (P9.8).
	Settings Settings
}

// ErrSessionLost is what a run on a lost Session reports instead of running.
var ErrSessionLost = errors.New("the session's connection to the server was lost")

// Open opens a session on srv in database ("" for srv's current one) and
// reads its state. ctx bounds the dial and the read.
func Open(ctx context.Context, srv *pgmo.Server, database string) (*Session, SessionState, error) {
	s := &Session{version: srv.Version(), mapErr: srv.MapError}
	conn, err := srv.OpenSession(ctx, database, pgmo.SessionHandlers{
		OnNotice:       s.onNotice,
		OnNotification: s.onNotification,
	})
	if err != nil {
		return nil, SessionState{}, err
	}
	s.conn = conn
	s.pid = conn.PgConn().PID()
	s.encoding = conn.PgConn().ParameterStatus(clientEncoding)
	var set Settings
	if err := conn.QueryRow(ctx, "SELECT pg_catalog.current_database(), "+settingsQuery[len("SELECT "):], unprepared).
		Scan(append([]any{&s.database}, set.dests()...)...); err != nil {
		s.Close()
		return nil, SessionState{}, s.mapError(err)
	}
	s.last = set
	st := s.state()
	st.Settings = set
	return s, st, nil
}

// mapError is err through mapErr, err itself without one.
func (s *Session) mapError(err error) error {
	if s.mapErr == nil {
		return err
	}
	return s.mapErr(err)
}

// onNotice is the session's pgmo.NoticeHandler: the notice joins the run in
// progress, in the order the server sent it relative to that run's command
// tags and errors.
func (s *Session) onNotice(n *pgconn.Notice) {
	m := noticeMessage(n)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sink != nil {
		s.sink.Messages = append(s.sink.Messages, m)
		return
	}
	s.pending = append(s.pending, m)
}

// onNotification is the session's pgmo.NotificationHandler. The server sends
// what a statement's commit notified after its command tag, but pgconn reads
// both before handing over the tag, so during a run it is held for
// flushNotified rather than shown ahead of its own NOTIFY. One sent while the
// session was idle is read, and so shown, with the next statement, as in psql.
func (s *Session) onNotification(n *pgconn.Notification) {
	m := Message{Text: notificationText(n)}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sink != nil {
		s.notified = append(s.notified, m)
		return
	}
	s.pending = append(s.pending, m)
}

// flushNotified adds the notifications read since the last call to the run
// in progress.
func (s *Session) flushNotified() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sink.Messages = append(s.sink.Messages, s.notified...)
	s.notified = nil
}

// attach makes res the run notices go to, leading with any that arrived
// since the last run; detach ends that.
func (s *Session) attach(res *Result) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res.Messages = append(res.Messages, s.pending...)
	s.pending = nil
	s.sink = res
}

func (s *Session) detach() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sink = nil
}

// PID is the backend's process id.
func (s *Session) PID() uint32 { return s.pid }

// Database is the session's database, current_database().
func (s *Session) Database() string { return s.database }

// Lost reports whether the session is known unusable; only a run,
// EndTransaction or Close finds out.
func (s *Session) Lost() bool { return s.lost.Load() }

// state is the session's state as the server last reported it. Reads
// nothing: the transaction status comes with every ReadyForQuery.
func (s *Session) state() SessionState {
	return SessionState{Database: s.database, PID: s.pid, Tx: TxStatus(s.conn.PgConn().TxStatus())}
}

// State is the session's state after the last statement it ran. Not while a
// run is in flight.
func (s *Session) State() SessionState { return s.state() }

// endTimeout bounds EndTransaction's COMMIT or ROLLBACK when the caller's
// context has no deadline.
const endTimeout = 30 * time.Second

// ErrCommitRolledBack is EndTransaction's answer to a COMMIT of a failed
// transaction: the server rolled it back instead, as it answers any COMMIT
// there ("ROLLBACK" for a tag), so nothing the user asked to keep was kept.
var ErrCommitRolledBack = errors.New("the transaction had failed, so COMMIT rolled it back")

// ErrCommitUnknown is EndTransaction's answer to a COMMIT that was sent and
// whose reply never came: the server may have committed before the connection
// broke, or rolled back.
var ErrCommitUnknown = errors.New("the connection was lost before the server answered COMMIT")

// EndTransaction commits (commit true) or rolls back the open transaction
// block, as closing a query window does after its "commit the transaction?"
// prompt. A session with none open does nothing. A COMMIT of a failed
// transaction rolls it back and returns ErrCommitRolledBack; one whose answer
// was lost returns an ErrCommitUnknown.
func (s *Session) EndTransaction(ctx context.Context, commit bool) error {
	s.busy.Lock()
	defer s.busy.Unlock()
	if s.Lost() {
		return ErrSessionLost
	}
	if !TxStatus(s.conn.PgConn().TxStatus()).Open() {
		return nil
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, endTimeout)
		defer cancel()
	}
	stmt := "ROLLBACK"
	if commit {
		stmt = "COMMIT"
	}
	tag, err := s.conn.PgConn().Exec(ctx, stmt).ReadAll()
	if s.conn.PgConn().IsClosed() {
		s.lost.Store(true)
	}
	if !TxStatus(s.conn.PgConn().TxStatus()).Open() {
		s.queried = false
	}
	if err != nil {
		if commit && s.Lost() && !pgconn.SafeToRetry(err) {
			return fmt.Errorf("%w: %w", ErrCommitUnknown, s.mapError(err))
		}
		return s.mapError(err)
	}
	if commit && len(tag) == 1 && tag[0].CommandTag.String() == "ROLLBACK" {
		return ErrCommitRolledBack
	}
	return nil
}

// closeTimeout bounds Close's goodbye to the server.
const closeTimeout = 5 * time.Second

// Close ends the session; the server rolls back an open transaction.
// Idempotent. It waits for a run in flight to give the connection back, so
// cancel that run first and call it off the UI goroutine.
func (s *Session) Close() {
	s.lost.Store(true)
	if s.conn == nil {
		return
	}
	s.busy.Lock()
	defer s.busy.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	_ = s.conn.Close(ctx)
}
