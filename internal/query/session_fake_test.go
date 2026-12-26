package query

import (
	"cmp"
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"
	"github.com/jackc/pgx/v5/pgproto3"
)

// fakeBackend is an in-memory PostgreSQL peer for what a live server cannot
// be made to do on cue: it answers each statement of the extended protocol
// with rows one-column rows (Execute's row limit kept), a NOTIFY with a notification after its tag, or, for the settings read, with settingsErr. It
// keeps a transaction status the way the server does.
type fakeBackend struct {
	rows        int
	settingsErr *pgproto3.ErrorResponse
	// savepointErr fails SAVEPOINT, and with it the transaction.
	savepointErr *pgproto3.ErrorResponse
	// typeOID is the type of a SELECT's column, 0 for text.
	typeOID uint32
	// cutOn is the simple query whose answer is a closed connection.
	cutOn string
	tx    byte
}

// noWatch ignores context ends, so a cancelled statement is read to its end.
type noWatch struct{}

func (noWatch) HandleCancel(context.Context) {}
func (noWatch) HandleUnwatchAfterCancel()    {}

// fakeSession is a Session on b.
func fakeSession(t *testing.T, b *fakeBackend) *Session {
	t.Helper()
	cfg, err := pgx.ParseConfig("host=fake user=u dbname=d sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	client, server := net.Pipe()
	cfg.LookupFunc = func(context.Context, string) ([]string, error) { return []string{"127.0.0.1"}, nil }
	cfg.DialFunc = func(context.Context, string, string) (net.Conn, error) { return client, nil }
	cfg.BuildContextWatcherHandler = func(*pgconn.PgConn) ctxwatch.Handler { return noWatch{} }
	b.tx = 'I'
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.serve(server)
	}()
	s := &Session{database: "d"}
	cfg.OnNotification = func(_ *pgconn.PgConn, n *pgconn.Notification) { s.onNotification(n) }
	conn, err := pgx.ConnectConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	s.conn = conn
	t.Cleanup(func() {
		s.Close()
		_ = server.Close()
		<-done
	})
	return s
}

func (b *fakeBackend) serve(raw net.Conn) {
	be := pgproto3.NewBackend(raw, raw)
	if _, err := be.ReceiveStartupMessage(); err != nil {
		return
	}
	be.Send(&pgproto3.AuthenticationOk{})
	be.Send(&pgproto3.BackendKeyData{ProcessID: 1, SecretKey: []byte{0, 0, 0, 2}})
	be.Send(&pgproto3.ReadyForQuery{TxStatus: b.tx})
	if be.Flush() != nil {
		return
	}
	sql, skip := "", false
	for {
		msg, err := be.Receive()
		if err != nil {
			return
		}
		switch m := msg.(type) {
		case *pgproto3.Terminate:
			return
		case *pgproto3.Sync:
			skip = false
			be.Send(&pgproto3.ReadyForQuery{TxStatus: b.tx})
			if be.Flush() != nil {
				return
			}
			continue
		case *pgproto3.Query:
			if b.cutOn != "" && m.String == b.cutOn {
				_ = raw.Close()
				return
			}
			// The savepoint around a read, and the settings read by SHOW.
			for q := range strings.SplitSeq(m.String, "; ") {
				if b.savepointErr != nil && strings.HasPrefix(q, "SAVEPOINT ") {
					b.tx = 'E'
					be.Send(b.savepointErr)
					break
				}
				switch {
				case strings.HasPrefix(q, "SHOW "):
					be.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{{Name: []byte("v"), DataTypeOID: 25}}})
					be.Send(&pgproto3.DataRow{Values: [][]byte{[]byte("0")}})
				case strings.HasPrefix(q, "ROLLBACK TO "):
					b.tx = 'T'
				}
				be.Send(&pgproto3.CommandComplete{CommandTag: []byte(strings.Fields(q)[0])})
			}
			be.Send(&pgproto3.ReadyForQuery{TxStatus: b.tx})
			if be.Flush() != nil {
				return
			}
		case *pgproto3.Parse:
			sql = strings.TrimSuffix(m.Query, ";")
			if strings.HasPrefix(sql, "SELECT pg_catalog.current_setting") {
				be.Send(b.settingsErr)
				if b.tx == 'T' {
					b.tx = 'E'
				}
				skip = true
				continue
			}
			be.Send(&pgproto3.ParseComplete{})
		case *pgproto3.Bind:
			if !skip {
				be.Send(&pgproto3.BindComplete{})
			}
		case *pgproto3.Describe:
			switch {
			case skip:
			case strings.HasPrefix(sql, "SELECT"):
				be.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{{Name: []byte("n"), DataTypeOID: cmp.Or(b.typeOID, 25), TypeModifier: -1}}})
			default:
				be.Send(&pgproto3.NoData{})
			}
		case *pgproto3.Execute:
			switch {
			case skip:
			case sql == "":
				be.Send(&pgproto3.EmptyQueryResponse{})
			case sql == "BEGIN":
				b.tx = 'T'
				be.Send(&pgproto3.CommandComplete{CommandTag: []byte("BEGIN")})
			case strings.HasPrefix(sql, "NOTIFY c"):
				be.Send(&pgproto3.CommandComplete{CommandTag: []byte("NOTIFY")})
				be.Send(&pgproto3.NotificationResponse{PID: 7, Channel: "c"})
			default:
				n := b.rows
				if m.MaxRows > 0 {
					n = min(n, int(m.MaxRows))
				}
				for range n {
					be.Send(&pgproto3.DataRow{Values: [][]byte{[]byte("x")}})
				}
				if m.MaxRows > 0 && n == int(m.MaxRows) {
					be.Send(&pgproto3.PortalSuspended{})
				} else {
					be.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT")})
				}
			}
		}
	}
}

// The settings read after a run is a statement of the user's transaction: one
// that fails (statement_timeout, a cancel landing late) is rolled back to a
// savepoint, so the transaction stays open. A block that has run no query is
// asked by SHOW alone, which a query would have ended SET TRANSACTION for.
func TestRunsSettingsReadSparesTheTransaction(t *testing.T) {
	timeout := &pgproto3.ErrorResponse{Severity: "ERROR", Code: "57014", Message: "canceling statement due to statement timeout"}
	s := fakeSession(t, &fakeBackend{settingsErr: timeout})
	res := s.Execute(t.Context(), "BEGIN")
	if res.Tx != TxActive || !res.SettingsRead || res.HasErrors() {
		t.Fatalf("BEGIN: tx %v, settings read %v, messages %+v", res.Tx, res.SettingsRead, res.Messages)
	}
	res = s.Execute(t.Context(), "SELECT 1")
	if res.Tx != TxActive || res.SettingsRead || res.SessionLost || res.HasErrors() {
		t.Fatalf("tx %v, settings read %v, lost %v; want active, false, false: %+v", res.Tx, res.SettingsRead, res.SessionLost, res.Messages)
	}
	// Outside a transaction the same failure costs only the reading.
	s = fakeSession(t, &fakeBackend{rows: 1, settingsErr: timeout})
	if res := s.Execute(t.Context(), "SELECT 1"); res.Tx != TxIdle || res.HasErrors() {
		t.Errorf("idle: tx %v, messages %+v", res.Tx, res.Messages)
	}
}

// failEndSink fails to close a set, as a file sink's last flush on a full
// disk does.
type failEndSink struct{ fail bool }

func (failEndSink) BeginSet([]string, []uint32) error { return nil }
func (failEndSink) Row([]string, []bool) error        { return nil }
func (f failEndSink) EndSet(int) error {
	if f.fail {
		return errors.New("disk full")
	}
	return nil
}

// A set stopped at Max fetch rows whose sink then fails to close is still
// reported cut, and the script stops either way (gossms 8a3071a).
func TestFetchCapSurvivesSinkFinalizerFailure(t *testing.T) {
	for _, tc := range []struct {
		name            string
		rows            int
		fail            bool
		cut, statements int
	}{
		{"capped", 3, false, 1, 1},
		{"capped, close fails", 3, true, 1, 1},
		{"complete, close fails", 2, true, 0, 1},
		{"complete", 2, false, 0, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fakeSession(t, &fakeBackend{rows: tc.rows, settingsErr: &pgproto3.ErrorResponse{Severity: "ERROR", Code: "XX000"}})
			res := s.ExecuteToSink(t.Context(), "SELECT n; SELECT m", failEndSink{tc.fail}, WithMaxRows(2))
			noted := strings.Contains(messageText(res), "only the first 2 rows were fetched")
			if res.SinkSetsTruncated != tc.cut || noted != (tc.cut > 0) || res.HasErrors() != tc.fail || res.Statements != tc.statements {
				t.Fatalf("cut %d noted %v errors %v statements %d; want %d %v %v %d: %+v", res.SinkSetsTruncated, noted,
					res.HasErrors(), res.Statements, tc.cut, tc.cut > 0, tc.fail, tc.statements, res.Messages)
			}
		})
	}
}

// Inside a transaction block the cap is the server's row limit: a set with
// more rows is cut without its tag, one at the cap is not, and either leaves
// the transaction open and the session at its next statement.
func TestFetchCapInATransaction(t *testing.T) {
	for _, tc := range []struct{ rows, kept, statements int }{{1, 1, 3}, {2, 2, 3}, {3, 2, 2}, {9, 2, 2}} {
		s := fakeSession(t, &fakeBackend{rows: tc.rows, settingsErr: &pgproto3.ErrorResponse{Severity: "ERROR", Code: "XX000"}})
		res := s.Execute(t.Context(), "BEGIN; SELECT n; SELECT m", WithMaxRows(2))
		cut := tc.rows > 2
		text := messageText(res)
		if len(res.Sets) == 0 || len(res.Sets[0].Rows) != tc.kept || res.Sets[0].Truncated != cut || res.Statements != tc.statements ||
			strings.Contains(text, "only the first 2 rows were fetched") != cut || strings.Contains(text, "SELECT\n") == cut {
			t.Errorf("%d rows: %d statements, sets %+v, messages:\n%s", tc.rows, res.Statements, res.Sets, text)
		}
		if res.SessionLost || strings.Contains(text, "\n\n") { // a blank line is the cut set's missing tag
			t.Errorf("%d rows: session lost %v, messages:\n%s", tc.rows, res.SessionLost, text)
		}
	}
}

// messageText is res's Messages as one text.
func messageText(res *Result) string {
	var b strings.Builder
	for _, m := range res.Messages {
		b.WriteString(m.Text)
		b.WriteString("\n")
	}
	return b.String()
}

// A notification shows after the tag of the statement it was read with; one
// read between runs leads the next run, and each shows once.
func TestNotificationsJoinMessages(t *testing.T) {
	const note = "Asynchronous notification \"c\" received from server process with PID 7.\n"
	s := fakeSession(t, &fakeBackend{settingsErr: &pgproto3.ErrorResponse{Severity: "ERROR", Code: "XX000"}})
	if got, want := messageText(s.Execute(t.Context(), "NOTIFY c; SELECT 1")), "NOTIFY\n"+note+"SELECT\n"; got != want {
		t.Errorf("run:\n%swant:\n%s", got, want)
	}
	s.onNotification(&pgconn.Notification{PID: 7, Channel: "c"})
	if got, want := messageText(s.Execute(t.Context(), "SELECT 1")), note+"SELECT\n"; got != want {
		t.Errorf("after an idle one:\n%swant:\n%s", got, want)
	}
	if got := messageText(s.Execute(t.Context(), "SELECT 1")); got != "SELECT\n" {
		t.Errorf("shown again:\n%s", got)
	}
}

// A savepoint that fails is a settings read that failed, not one that read
// empty settings.
func TestFailedSavepointIsNoSettingsRead(t *testing.T) {
	b := &fakeBackend{}
	s := fakeSession(t, b)
	s.last = Settings{SearchPath: "public"}
	b.savepointErr = &pgproto3.ErrorResponse{Severity: "ERROR", Code: "57014", Message: "canceling statement due to user request"}
	res := s.Execute(t.Context(), "BEGIN")
	if res.SettingsRead || res.Tx != TxFailed || !res.HasErrors() {
		t.Errorf("settings read %v, tx %v, messages %+v; want false, failed, an error", res.SettingsRead, res.Tx, res.Messages)
	}
	if s.last.SearchPath != "public" {
		t.Errorf("the last settings became %+v", s.last)
	}
}

// A user type's name is read between statements: a savepoint that fails there
// fails the user's block, so the script stops and says why, once.
func TestTypeNameReadFailingTheBlockStopsTheScript(t *testing.T) {
	denied := &pgproto3.ErrorResponse{Severity: "ERROR", Code: "57014", Message: "no savepoint"}
	s := fakeSession(t, &fakeBackend{rows: 1, savepointErr: denied, typeOID: 99999})
	res := s.Execute(t.Context(), "BEGIN; SELECT 1; SELECT 2")
	if res.Statements != 2 || !res.Stopped || res.Tx != TxFailed || len(res.Sets) != 1 {
		t.Fatalf("statements %d, stopped %v, tx %v, sets %d", res.Statements, res.Stopped, res.Tx, len(res.Sets))
	}
	n := 0
	for _, m := range res.Messages {
		if m.Text == readFailedBlock {
			n++
		}
	}
	if n != 1 {
		t.Errorf("told %d times: %+v", n, res.Messages)
	}
}

// A COMMIT whose answer never comes may have committed: only a connection
// known to be gone before it was sent is a transaction rolled back.
func TestEndTransactionLostAnswer(t *testing.T) {
	for _, stmt := range []string{"COMMIT", "ROLLBACK"} {
		s := fakeSession(t, &fakeBackend{cutOn: stmt})
		if res := s.Execute(t.Context(), "BEGIN"); res.Tx != TxActive {
			t.Fatalf("BEGIN: tx %v, %+v", res.Tx, res.Messages)
		}
		err := s.EndTransaction(t.Context(), stmt == "COMMIT")
		if err == nil || !s.Lost() || errors.Is(err, ErrCommitUnknown) != (stmt == "COMMIT") {
			t.Errorf("%s: lost %v, %v", stmt, s.Lost(), err)
		}
		if err := s.EndTransaction(t.Context(), true); !errors.Is(err, ErrSessionLost) || errors.Is(err, ErrCommitUnknown) {
			t.Errorf("COMMIT on a lost session: %v", err)
		}
	}
}
