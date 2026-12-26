package query_test

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/radix29/pgmo"

	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/db/sshtest"
	"github.com/radix29/pgms/internal/query"
)

// leakyConn is a transport conn whose read failure names the far side, as
// a network error's text may: the stub's address, the bastion's.
type leakyConn struct{ net.Conn }

func (c leakyConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if err != nil {
		err = errors.New("read tcp 127.0.0.1:50432->" + sshtest.Canary + ": connection reset")
	}
	return n, err
}

// A tunnel dropped mid-statement — a query, the implicit BEGIN autocommit
// off opens, a Parse, the estimated plan's BEGIN and its EXPLAIN: on SSH the
// statement's message is the mapper's fixed text; on a direct route (no
// mapper) it is the driver's.
func TestStatementNetworkErrorMapped(t *testing.T) {
	run := func(t *testing.T, drop func(sql string) bool, act func(*query.Session) *query.Result, opts ...pgmo.ServerOption) string {
		pg := &sshtest.PGFake{Database: "appdb", Answer: func(sql string) (sshtest.Reply, bool) {
			return sshtest.Reply{Drop: true}, drop(sql)
		}}
		dial := func(context.Context, string, string) (net.Conn, error) {
			client, server := net.Pipe()
			go pg.Serve(server)
			return leakyConn{client}, nil
		}
		lookup := func(_ context.Context, host string) ([]string, error) { return []string{host}, nil }
		co := pgmo.ConnectionOptions{Host: "db.internal", Port: 5432, Database: "appdb", User: "u", SSLMode: pgmo.SSLModeDisable}
		srv, err := pgmo.Connect(t.Context(), co, append(opts, pgmo.WithTransport(dial, lookup))...)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(srv.Close)
		sess, _, err := query.Open(t.Context(), srv, "")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(sess.Close)
		res := act(sess)
		var texts []string
		for _, m := range res.Messages {
			if m.IsError {
				texts = append(texts, m.Text)
			}
		}
		if len(texts) == 0 {
			t.Fatalf("the dropped statement reported no error: %+v", res.Messages)
		}
		return strings.Join(texts, "\n")
	}
	isBegin := func(sql string) bool { return sql == "BEGIN" }
	failed := db.ErrText(db.RouteSSH, errors.New("a network error"))
	// canary: the driver's text carries the read error's.
	legs := []struct {
		name   string
		canary bool
		drop   func(string) bool
		act    func(*query.Session) *query.Result
	}{
		{"execute", true, func(sql string) bool { return strings.Contains(sql, "SELECT 2") },
			func(s *query.Session) *query.Result { return s.Execute(t.Context(), "SELECT 2") }},
		{"implicit_begin", true, isBegin,
			func(s *query.Session) *query.Result {
				return s.Execute(t.Context(), "SELECT 2", query.WithAutocommit(false))
			}},
		{"parse", true, func(sql string) bool { return strings.Contains(sql, "SELECT 2") },
			func(s *query.Session) *query.Result { return s.Parse(t.Context(), "SELECT 2") }},
		{"plan_setup", true, isBegin,
			func(s *query.Session) *query.Result { return s.ExplainEstimated(t.Context(), "SELECT 2") }},
		{"plan", true, func(sql string) bool { return strings.HasPrefix(sql, "EXPLAIN") },
			func(s *query.Session) *query.Result { return s.ExplainEstimated(t.Context(), "SELECT 2") }},
	}
	t.Run("ssh", func(t *testing.T) {
		for _, leg := range legs {
			t.Run(leg.name, func(t *testing.T) {
				text := run(t, leg.drop, leg.act, pgmo.WithErrorMapper(db.MapDriverError))
				if !strings.Contains(text, failed) || strings.Contains(text, sshtest.Canary) || strings.Contains(text, "127.0.0.1") {
					t.Errorf("message %q, want the mapper's %q and no raw network text", text, failed)
				}
			})
		}
	})
	t.Run("direct", func(t *testing.T) {
		for _, leg := range legs {
			t.Run(leg.name, func(t *testing.T) {
				if text := run(t, leg.drop, leg.act); strings.Contains(text, failed) || leg.canary != strings.Contains(text, sshtest.Canary) {
					t.Errorf("direct text changed: %q", text)
				}
			})
		}
	})
}

// The session's own reads — Open's state read and EndTransaction — map a
// dropped tunnel's error on SSH as a statement's; a direct one keeps it.
func TestSessionNetworkErrorMapped(t *testing.T) {
	open := func(t *testing.T, drop func(string) bool, opts ...pgmo.ServerOption) (*query.Session, error) {
		pg := &sshtest.PGFake{Database: "appdb", Answer: func(sql string) (sshtest.Reply, bool) {
			return sshtest.Reply{Drop: true}, drop(sql)
		}}
		dial := func(context.Context, string, string) (net.Conn, error) {
			client, server := net.Pipe()
			go pg.Serve(server)
			return leakyConn{client}, nil
		}
		lookup := func(_ context.Context, host string) ([]string, error) { return []string{host}, nil }
		co := pgmo.ConnectionOptions{Host: "db.internal", Port: 5432, Database: "appdb", User: "u", SSLMode: pgmo.SSLModeDisable}
		srv, err := pgmo.Connect(t.Context(), co, append(opts, pgmo.WithTransport(dial, lookup))...)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(srv.Close)
		sess, _, err := query.Open(t.Context(), srv, "")
		if sess != nil {
			t.Cleanup(sess.Close)
		}
		return sess, err
	}
	isState := func(sql string) bool { return strings.HasPrefix(sql, "SELECT pg_catalog.current_database(), ") }
	isCommit := func(sql string) bool { return sql == "COMMIT" }
	failed := db.ErrText(db.RouteSSH, errors.New("a network error"))
	for _, leg := range []struct {
		name string
		drop func(string) bool
		act  func(*query.Session, error) error
	}{
		{"open", isState, func(_ *query.Session, err error) error { return err }},
		{"end_transaction", isCommit, func(s *query.Session, err error) error {
			if err != nil {
				t.Fatal(err)
			}
			s.Execute(t.Context(), "BEGIN")
			return s.EndTransaction(t.Context(), true)
		}},
	} {
		t.Run(leg.name, func(t *testing.T) {
			if err := leg.act(open(t, leg.drop, pgmo.WithErrorMapper(db.MapDriverError))); err == nil || !strings.HasSuffix(err.Error(), failed) || strings.Contains(err.Error(), sshtest.Canary) {
				t.Errorf("ssh: %v, want it to end in the mapper's %q", err, failed)
			}
			if err := leg.act(open(t, leg.drop)); err == nil || err.Error() == failed {
				t.Errorf("direct: %v, want the driver's error", err)
			}
		})
	}
}
