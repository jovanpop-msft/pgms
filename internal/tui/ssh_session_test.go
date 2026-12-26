package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/db/sshtest"
	"github.com/radix29/pgms/internal/dump"
	"github.com/radix29/pgms/internal/query"
	"github.com/radix29/pgms/internal/tui/gate"
	"github.com/radix29/tuikit/propsheet"
)

// awaitedWithin reports whether db.AwaitSSHCleanups returned within d.
func awaitedWithin(d time.Duration) bool {
	done := make(chan struct{})
	go func() { db.AwaitSSHCleanups(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

// Quitting waits, within the shutdown budget, for the SSH owners' closes:
// their pools' checkouts and the pool pgmo discarded on the 28P01 retry.
func TestAppShutdownFence(t *testing.T) {
	scratchConfigHome(t)
	var startups atomic.Int32
	pg := &sshtest.PGFake{Database: pgmotest.DefaultDatabase, Password: "fi",
		Startups: func(map[string]string) { startups.Add(1) }}
	f := newSSHFixture(t, pg.Serve, true, "")
	opts := f.draft
	// "ﬁ" fails 28P01; pgmo retries with SASLprep's "fi" on a new pool.
	opts.Password = "\ufb01"
	opts.RecordID, opts.SSHState, opts.SSLMode = "fixture", config.SSHStateValid, "disable"
	root, err := db.ConnectSSH(t.Context(), opts, db.RoleExplorer, db.SSHSecrets{})
	if err != nil {
		t.Fatal(err)
	}
	if startups.Load() < 2 {
		t.Fatalf("%d startups, want pgmo's retry", startups.Load())
	}
	held, err := root.Server.Pool().Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	a := newTestApp()
	a.connections = []*db.ServerConn{root}
	var released atomic.Bool
	go func() {
		time.Sleep(300 * time.Millisecond)
		released.Store(true)
		held.Release()
	}()
	start := time.Now()
	a.shutdown()
	if !released.Load() {
		t.Error("quitting returned before the owner's close ended")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("quitting took %v", d)
	}
	if !awaitedWithin(time.Second) {
		t.Error("a cleanup outlived the fence")
	}
}

// Closing an SSH query window fences its owner at once and drains it in
// the background; the root on the same tunnel keeps working.
func TestOwnerCloseFenceAndDrain(t *testing.T) {
	root := sshConn(t, &sshtest.PGFake{})
	a, qp := newQueryApp(t)
	a.connectForQueryPanel(qp, root, pgmotest.DefaultDatabase, nil)
	drainUntil(t, a, func() bool { return qp.connected() }, "the panel's connect")
	if qp.conn == root {
		t.Fatal("the panel shares the root's owner")
	}
	held, err := qp.conn.Server.Pool().Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	qp.Close()
	if d := time.Since(start); d > time.Second {
		t.Errorf("the close blocked %v", d)
	}
	if err := root.Server.Pool().Ping(t.Context()); err != nil {
		t.Errorf("the sibling owner: %v", err)
	}
	if awaitedWithin(200 * time.Millisecond) {
		t.Error("the owner drained with a checkout held")
	}
	held.Release()
	if !awaitedWithin(5 * time.Second) {
		t.Error("the owner did not drain")
	}
}

// A query window that lost its session on SSH keeps its SQL; Reconnect
// opens a new session through the same route, even when the lost
// connection was the route's last owner.
func TestQueryConnectionLostSSHReconnect(t *testing.T) {
	t.Run("ssh", func(t *testing.T) {
		const sql = "SELECT 1; SELECT 2"
		conn := sshConn(t, &sshtest.PGFake{Answer: fakeAnswer("SELECT 2", sshtest.Reply{Err: sshtest.Fatal("57P01", "terminating "+canary)})})
		e, qp := sessionPanel(t, conn)
		qp.editor.SetText(sql)
		qp.Execute()
		drainUntil(t, e.App, func() bool { return !qp.executing && qp.result != nil }, "the run")
		texts := messageTexts(qp.result)
		if !qp.result.SessionLost || !strings.Contains(strings.Join(texts, "\n"), sessionLostMessage) {
			t.Fatalf("lost %v, messages %q", qp.result.SessionLost, texts)
		}
		if qp.connected() || qp.editor.Text() != sql {
			t.Errorf("connected %v, SQL %q", qp.connected(), qp.editor.Text())
		}
		// The lost owner's close has ended: the route has no other owner.
		db.AwaitSSHCleanups()
		qp.Reconnect()
		drainUntil(t, e.App, reconnected(e.App, qp), "the reconnect")
		if !qp.connected() || qp.session == nil || qp.session.Lost() {
			t.Fatalf("status %q", e.statusText)
		}
		if res := qp.session.Execute(t.Context(), "SELECT 1"); res.HasErrors() {
			t.Errorf("the new session: %q", messageTexts(res))
		}
		qp.Close()
	})
	// The lost connection was the route's last owner: Reconnect keeps the
	// pinned stub rather than re-reading the changed service file.
	t.Run("last_owner", func(t *testing.T) {
		a, qp, stub := servicePanel(t, &sshtest.PGFake{Answer: fakeAnswer("SELECT 2", sshtest.Reply{Err: sshtest.Fatal("57P01", "terminating "+canary)})})
		was := stubID(t, stub)
		qp.editor.SetText("SELECT 2")
		qp.Execute()
		drainUntil(t, a, func() bool { return !qp.executing && qp.result != nil }, "the run")
		if !qp.result.SessionLost {
			t.Fatalf("messages %q", messageTexts(qp.result))
		}
		db.AwaitSSHCleanups()
		qp.Reconnect()
		drainUntil(t, a, reconnected(a, qp), "the reconnect")
		if !qp.connected() {
			t.Fatalf("status %q", a.statusText)
		}
		sameStub(t, stub, was)
		stubGone(t, a, qp)
	})
}

// canary is a server's or bastion's own text: on an SSH route it reaches
// no status line, dialog or log (D158).
const canary = sshtest.Canary

// egressApp is a test App with the status history and the log captured.
type egressApp struct {
	*App
	log *bytes.Buffer
}

func newEgressApp(t *testing.T, a *App) *egressApp {
	if a == nil {
		a = newTestApp()
	}
	if a.statusHistoryDialog == nil {
		a.statusHistoryDialog = NewStatusHistoryDialog(a)
	}
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &egressApp{a, &buf}
}

// texts is everything the App showed or logged.
func (e *egressApp) texts() []string {
	out := append([]string{e.statusText, e.log.String()}, e.statusHistoryDialog.Lines()...)
	if d := e.alertDialog(); d.Visible() {
		out = append(out, d.Message())
	}
	return out
}

// noCanary is the canary nowhere, on either route.
func noCanary(t *testing.T, texts ...string) {
	t.Helper()
	if all := strings.Join(texts, "\n"); strings.Contains(all, canary) {
		t.Errorf("the canary reached the output:\n%s", all)
	}
}

// fakeAnswer is a PGFake Answer: r for any statement holding match.
func fakeAnswer(match string, r sshtest.Reply) func(string) (sshtest.Reply, bool) {
	return func(sql string) (sshtest.Reply, bool) { return r, strings.Contains(sql, match) }
}

// messageTexts is res's Messages tab.
func messageTexts(res *query.Result) []string {
	if res == nil {
		return nil
	}
	out := make([]string, len(res.Messages))
	for i, m := range res.Messages {
		out[i] = m.Text
	}
	return out
}

// sessionPanel is a query window with a real session on conn.
func sessionPanel(t *testing.T, conn *db.ServerConn) (*egressApp, *QueryPanel) {
	t.Helper()
	a, qp := newQueryApp(t)
	sess, state, _, err := openSessionOn(t.Context(), conn, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sess.Close)
	qp.conn, qp.session, qp.database, qp.tx = conn, sess, conn.Opts.Database, state.Tx
	return newEgressApp(t, a), qp
}

// tuiFuncs is every function declared in internal/tui's non-test files, by
// Receiver.Name or Name.
func tuiFuncs(t *testing.T) map[string]*ast.FuncDecl {
	t.Helper()
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*ast.FuncDecl{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			key := fd.Name.Name
			if fd.Recv != nil && len(fd.Recv.List) == 1 {
				typ := fd.Recv.List[0].Type
				if star, ok := typ.(*ast.StarExpr); ok {
					typ = star.X
				}
				if idx, ok := typ.(*ast.IndexExpr); ok {
					typ = idx.X
				}
				if id, ok := typ.(*ast.Ident); ok {
					key = id.Name + "." + key
				}
			}
			out[key] = fd
		}
	}
	return out
}

// exprName is a call's function as written: "query.Open", "Execute" for
// qp.Execute.
func exprName(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		if id, ok := e.X.(*ast.Ident); ok && id.Name == "query" {
			return "query." + e.Sel.Name
		}
		return e.Sel.Name
	}
	return ""
}

// indexAction presses label among conn's index Properties actions (index
// ix on app.t) and returns its status row once the run settles.
func indexAction(t *testing.T, e *egressApp, conn *db.ServerConn, label string) string {
	t.Helper()
	d := &PropDialog{app: e.App, sc: conn, ctx: t.Context()}
	rows := indexActionRows(d, indexRelation{sc: conn, dbName: pgmotest.DefaultDatabase, schema: "app", rel: "t"}, &pgmo.Index{Name: "ix"}, gate.Target{})
	pressButton(t, propsheet.NewForm(rows...), label)
	status := rows[slices.IndexFunc(rows, func(r propsheet.Row) bool {
		s, ok := r.(*propsheet.StaticRow)
		return ok && s.Label() == "Last action"
	})].(*propsheet.StaticRow)
	drainUntil(t, e.App, func() bool { return !strings.HasSuffix(status.Value(), "...") }, "the index action")
	return status.Value()
}

// routedFake is an open SSH connection whose statements a pgmotest fake
// answers, through the mapper the tunnel installs (D158).
func routedFake(t *testing.T) (*db.ServerConn, *pgmotest.Fake) {
	t.Helper()
	f := pgmotest.New(t)
	sc := sshConn(t, &sshtest.PGFake{})
	t.Cleanup(sc.Server.Close)
	sc.Server = f.Server(pgmo.WithErrorMapper(db.MapDriverError))
	return sc, f
}

// openSessionOn opens a query session on conn as openQuerySessionVia does,
// conn left open on a failure.
func openSessionOn(ctx context.Context, conn *db.ServerConn, _ []sessionPin) (
	*query.Session, query.SessionState, []string, error) {
	octx, settle := conn.SSHSessionStart(ctx)
	sess, state, err := query.Open(octx, conn.Server, "")
	if err = settle(err); err != nil {
		return nil, query.SessionState{}, nil, fmt.Errorf("open a session: %w", err)
	}
	return sess, state, nil, nil
}

// A network error reaches a TUI display site through pgmo's error mapper:
// on SSH its text is safe at the site's own err.Error(); on a direct route
// the same site shows its text unchanged (D158).
func TestTUIDriverErrorSSHSafe(t *testing.T) {
	run := func(sc *db.ServerConn, f *pgmotest.Fake) string {
		a := newTestApp()
		d := NewGenerateScriptsDialog(a)
		d.findPgDump = func(context.Context, string) (*dump.Client, error) { return nil, errors.New("no pg_dump") }
		d.show(sc, pgmotest.DefaultDatabase)
		drainUntil(t, a, func() bool { return d.engine != nil }, "the General page")
		f.On("", pgmotest.Fail(errors.New("read tcp "+canary)))
		d.engine.SetSelected(genScriptsPgMS)
		d.script()
		task := a.tasks.All()[0]
		drainUntil(t, a, func() bool { return task.Done }, "the task")
		if task.Err == nil {
			t.Fatal("the failed read reported no error")
		}
		return task.Err.Error()
	}
	t.Run("ssh", func(t *testing.T) {
		sc, f := routedFake(t)
		text := run(sc, f)
		noCanary(t, text)
	})
	t.Run("direct", func(t *testing.T) {
		sc, f := opFake(t)
		if text := run(sc, f); !strings.Contains(text, canary) {
			t.Errorf("direct text changed: %q", text)
		}
	})
}
