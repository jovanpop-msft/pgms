package tui

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/db/sshtest"
	"github.com/radix29/pgms/internal/dump"
	"github.com/radix29/pgms/internal/maintenance"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// sshFixture is a bastion forwarding db.internal:5432 to a PostgreSQL peer,
// and draft, the unsaved SSH profile reaching it with a key file. The
// config home must be isolated first (scratchConfigHome).
type sshFixture struct {
	srv     *sshtest.Server
	addr    string
	hostKey ssh.PublicKey
	draft   config.Connection
}

// newSSHFixture starts the bastion in front of serve; pinned pins its host
// key in pgMS's store; a non-empty phrase encrypts the key file; edit, if
// any, changes the server before it starts.
func newSSHFixture(t *testing.T, serve func(net.Conn), pinned bool, phrase string, edit ...func(*sshtest.Server)) *sshFixture {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
	_, k, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(k)
	block, err := ssh.MarshalPrivateKey(k, "")
	if phrase != "" {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(k, "", []byte(phrase))
	}
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	_, h, _ := ed25519.GenerateKey(rand.Reader)
	hostKey, _ := ssh.NewSignerFromKey(h)
	f := &sshFixture{hostKey: hostKey.PublicKey()}
	f.srv = &sshtest.Server{HostKeys: []ssh.Signer{hostKey}, User: "u",
		AuthorizedKeys: []ssh.PublicKey{signer.PublicKey()},
		Targets:        map[string]string{"db.internal:5432": ln.Addr().String()}}
	for _, e := range edit {
		e(f.srv)
	}
	if f.addr, err = f.srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.srv.Close)
	if pinned {
		f.pin(t)
	}
	host, p, _ := net.SplitHostPort(f.addr)
	port, _ := strconv.Atoi(p)
	f.draft = config.Connection{AuthMethod: config.AuthPassword, Host: "db.internal", Port: 5432,
		Database: pgmotest.DefaultDatabase, User: "pg", Password: "pw", SSLMode: "prefer",
		SSH: &config.SSHSettings{Host: host, Port: port, User: "u", Auth: config.SSHAuthKey, KeyFile: keyFile}}
	return f
}

// pin writes the bastion's host key to pgMS's own known_hosts.
func (f *sshFixture) pin(t *testing.T) {
	t.Helper()
	store := filepath.Join(config.ConfigDir(), "known_hosts")
	if err := os.MkdirAll(filepath.Dir(store), 0o700); err != nil {
		t.Fatal(err)
	}
	line := knownhosts.Line([]string{knownhosts.Normalize(f.addr)}, f.hostKey) + "\n"
	if err := os.WriteFile(store, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
}

// sshConn is an open connection to pg over a real tunnel, its host key
// pinned in a scratch config home.
func sshConn(t *testing.T, pg *sshtest.PGFake) *db.ServerConn {
	t.Helper()
	scratchConfigHome(t)
	if pg.Database == "" {
		pg.Database = pgmotest.DefaultDatabase
	}
	f := newSSHFixture(t, pg.Serve, true, "")
	opts := f.draft
	opts.RecordID, opts.SSHState, opts.SSLMode = "fixture", config.SSHStateValid, "disable"
	sc, err := db.ConnectSSH(t.Context(), opts, db.RoleExplorer, db.SSHSecrets{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sc.Close)
	return sc
}

// submitDraft fills the shown dialog with c and presses Connect.
func submitDraft(d *ConnectDialog, c config.Connection) {
	d.Show()
	d.PreFill(&c)
	d.connectFromForm()
}

func waitConnect(t *testing.T, a *App, d *ConnectDialog) {
	t.Helper()
	drainUntil(t, a, func() bool { return !d.connecting }, "the connect")
}

// configFiles is every file under the config directory, read.
func configFiles(t *testing.T) string {
	t.Helper()
	var all strings.Builder
	filepath.WalkDir(config.ConfigDir(), func(p string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			b, _ := os.ReadFile(p)
			all.Write(b)
		}
		return nil
	})
	return all.String()
}

// The secrets typed for an SSH connect (DB password, key passphrase, both
// remembered) reach no status, log, screen or config file in clear.
func TestSSHSecretCanary(t *testing.T) {
	a, d := newConnectApp(t)
	e := newEgressApp(t, a)
	phrase := "pp-" + canary
	stub := &sshtest.PGStub{}
	f := newSSHFixture(t, stub.Serve, true, phrase)
	c := f.draft
	c.Password = "pw-" + canary
	d.Show()
	d.PreFill(&c)
	d.fPassphrase.SetValue(phrase)
	d.cbRememberPhrase.SetChecked(true)
	d.connectFromForm()
	waitConnect(t, a, d)
	waitForSaves(t, a)
	if len(a.connections) != 1 {
		t.Fatalf("not connected: %q", e.texts())
	}
	a.draw()
	noCanary(t, append(e.texts(), screenText(screenOf(a), 40), configFiles(t))...)
}

// The preview of an unauthorized SSH draft is the route note only: no
// credential read, no dial.
func TestRouteSnapshotRequiredOnEveryPath(t *testing.T) {
	t.Run("tui", func(t *testing.T) {
		a, d := newConnectApp(t)
		f := newSSHFixture(t, (&sshtest.PGStub{}).Serve, true, "")
		d.Show()
		d.PreFill(&f.draft)
		d.setTab(connectTabString)
		a.draw()
		if got := d.fConnStr.Text(); got != "" {
			t.Errorf("unauthorized preview %q", got)
		}
		if !strings.Contains(d.connStrNote.Text(), sshConnStrNote) {
			t.Errorf("note %q", d.connStrNote.Text())
		}
		if c := f.srv.Counts(); c.AuthRequested || c.PGDials != 0 {
			t.Errorf("the preview dialled: %+v", c)
		}

		// Reconnect of a tab whose record is not authorized: refused before
		// any credential is read or the bastion is dialled.
		qa, qp := newQueryApp(t)
		opts := f.draft
		opts.RecordID, opts.SSHState, opts.Password = "r1", config.SSHStateNotAuthorized, ""
		qp.conn, qp.database = &db.ServerConn{Opts: opts}, opts.Database
		before := configFiles(t)
		qp.Reconnect()
		drainUntil(t, qa, func() bool { return qp.connectingTo == "" }, "the refusal")
		if !strings.HasPrefix(qa.statusText, "Connection error") || !strings.Contains(qa.statusText, "This SSH route is not authorized") || qp.connected() || configFiles(t) != before {
			t.Errorf("status %q", qa.statusText)
		}
		noContact(t, f)

		// A live tab whose record lost its authorization: the held route
		// reaches the dial, which refuses it (fail closed).
		conn := sshConn(t, &sshtest.PGFake{})
		conn.Opts.SSHState = config.SSHStateNotAuthorized
		qa, qp = newQueryApp(t)
		qp.conn, qp.database = conn, conn.Opts.Database
		qp.Reconnect()
		drainUntil(t, qa, func() bool { return qp.connectingTo == "" }, "the refusal")
		if !strings.Contains(qa.statusText, "This SSH route is not authorized") || qp.connected() {
			t.Errorf("held-route reconnect: status %q", qa.statusText)
		}
	})
}

// startupFails is an open SSH connection whose later sessions send a
// notice, then refuse with a FATAL.
func startupFails(t *testing.T) *db.ServerConn {
	var armed atomic.Bool
	conn := sshConn(t, &sshtest.PGFake{Startup: func(int) []pgproto3.BackendMessage {
		if !armed.Load() {
			return nil
		}
		return []pgproto3.BackendMessage{sshtest.Notice("startup " + canary), sshtest.Fatal("53300", "too many "+canary)}
	}})
	armed.Store(true)
	return conn
}

// A query window's session start refused on SSH: the settled error, its
// text the route's, never the server's.
func TestSSHDedicatedSessionStartFailsTUI(t *testing.T) {
	conn := startupFails(t)
	a, qp := newQueryApp(t)
	e := newEgressApp(t, a)
	_, _, _, err := openSessionOn(t.Context(), conn, nil)
	se, ok := errors.AsType[*db.SSHError](err)
	if !ok || !se.Final() {
		t.Fatalf("err %v (%T), want a final SSHError", err, err)
	}
	// The production open reports settle's error, not the open's own.
	_, _, _, _, verr := openQuerySessionVia(t.Context(), nil, func(context.Context) (*db.ServerConn, error) { return startupFails(t), nil })
	if vse, ok := errors.AsType[*db.SSHError](verr); !ok || !vse.Final() {
		t.Errorf("openQuerySessionVia: err %v (%T), want a final SSHError", verr, verr)
	}
	a.connectForQueryPanel(qp, conn, pgmotest.DefaultDatabase, nil)
	drainUntil(t, a, func() bool { return strings.HasPrefix(a.statusText, "Connection error") || a.alertDialog().Visible() }, "the failed open")
	// The status names the panel's own attempt, the one the log traces.
	if _, id, _ := strings.Cut(a.statusText, "(attempt="); len(id) < 8 || !strings.Contains(e.log.String(), "attempt="+id[:8]) || id[:8] == se.AttemptID {
		t.Errorf("status %q: not the panel's attempt", a.statusText)
	}
	noCanary(t, append(e.texts(), err.Error())...)
}

func TestMaintenanceSetupFailureOrdering(t *testing.T) {
	t.Run("tui", func(t *testing.T) {
		conn := startupFails(t)
		e := newEgressApp(t, nil)
		op := maintenance.Op{Command: maintenance.Vacuum, Target: maintenance.Target{Scope: maintenance.ScopeRelation,
			DBName: pgmotest.DefaultDatabase, Schema: "app", Relation: "t"}}
		node := &explorerNode{label: "t", data: nodeData{Type: NodeTable, Schema: "app", Name: "t", DBName: pgmotest.DefaultDatabase, conn: conn}}
		e.runMaintenance(conn, node, "Vacuum", op)
		drainUntil(t, e.App, func() bool { return strings.HasPrefix(e.statusText, "Failed: ") }, "the failed run")
		noCanary(t, e.texts()...)

		// The index Properties actions show no server text either.
		e = newEgressApp(t, nil)
		row := indexAction(t, e, startupFails(t), "Analyze")
		if !strings.HasPrefix(row, "Error: ") {
			t.Fatalf("status row %q", row)
		}
		noCanary(t, append(e.texts(), row)...)
	})
}

// failOnce fails a statement's first run with a network error, then
// answers no rows.
func failOnce() pgmotest.Responder {
	var n atomic.Int32
	return func(pgmotest.Query) pgmotest.Result {
		if n.Add(1) == 1 {
			return pgmotest.Result{Err: errors.New("read tcp " + canary)}
		}
		return pgmotest.Result{}
	}
}

// A failed read on SSH leaves the explorer and the monitor able to read
// again: the next one succeeds.
func TestExplorerAndMonitorNextReadRecover(t *testing.T) {
	t.Run("explorer", func(t *testing.T) {
		sc, f := routedFake(t)
		f.On("pg_namespace", failOnce())
		e := newEgressApp(t, nil)
		folder := &explorerNode{label: "Schemas", data: nodeData{Type: NodeSchemas, DBName: pgmotest.DefaultDatabase, conn: sc}}
		if kids := e.fetchChildren(t.Context(), folder); len(kids) != 1 || kids[0].data.Type != NodeError {
			t.Fatalf("first read: %d children, want the error node", len(kids))
		}
		for _, k := range e.fetchChildren(t.Context(), folder) {
			if k.data.Type == NodeError {
				t.Errorf("the next read failed: %q", k.label)
			}
		}
		noCanary(t, e.texts()...)
	})
	t.Run("monitor", func(t *testing.T) {
		am := hostedActivityMonitor(t, 140, 30)
		e := newEgressApp(t, am.app)
		sc, f := routedFake(t)
		f.On("pg_stat_activity", failOnce())
		f.On("pg_wait_events", pgmotest.Rows())
		am.feedConn = sc
		am.setTab(amTabProcesses)
		drainUntil(t, e.App, func() bool { return !am.procs.busy && am.procs.status != "" }, "the failed read")
		failed := am.procs.status
		am.refresh()
		drainUntil(t, e.App, func() bool { return !am.procs.busy && am.procs.status != failed }, "the next read")
		noCanary(t, append(e.texts(), failed, am.procs.status)...)
	})
	// The bastion connection dies under the explorer: its next read redials
	// the tunnel, without a prompt.
	t.Run("explorer_tunnel_loss", func(t *testing.T) {
		scratchConfigHome(t)
		pg := &sshtest.PGFake{Database: pgmotest.DefaultDatabase}
		f := newSSHFixture(t, pg.Serve, false, "")
		cut := newCutter(t, f.addr)
		f.addr = cut.addr
		f.pin(t)
		host, p, _ := net.SplitHostPort(cut.addr)
		opts := f.draft
		opts.SSH.Host, opts.SSH.Port = host, atoi(p)
		opts.RecordID, opts.SSHState, opts.SSLMode = "fixture", config.SSHStateValid, "disable"
		sc, err := db.ConnectSSH(t.Context(), opts, db.RoleExplorer, db.SSHSecrets{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(sc.Close)
		e := newEgressApp(t, nil)
		folder := &explorerNode{label: "Schemas", data: nodeData{Type: NodeSchemas, DBName: pgmotest.DefaultDatabase, conn: sc}}
		failed := func() bool {
			for _, k := range e.fetchChildren(t.Context(), folder) {
				if k.data.Type == NodeError {
					return true
				}
			}
			return false
		}
		if failed() {
			t.Fatal("the read before the loss failed")
		}
		dials := cut.accepts.Load()
		cut.cut()
		if first, second := failed(), failed(); first && second {
			t.Errorf("the read after the loss did not recover: %q", e.statusText)
		}
		if cut.accepts.Load() == dials {
			t.Error("the tunnel was not dialled again")
		}
		noCanary(t, e.texts()...)
	})
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

// cutter forwards loopback connections to target until cut ends those open.
type cutter struct {
	addr    string
	accepts atomic.Int32
	mu      sync.Mutex
	conns   []net.Conn
}

func newCutter(t *testing.T, target string) *cutter {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := &cutter{addr: ln.Addr().String()}
	t.Cleanup(func() { ln.Close(); c.cut() })
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", target)
			if err != nil {
				in.Close()
				continue
			}
			c.accepts.Add(1)
			c.mu.Lock()
			c.conns = append(c.conns, in, out)
			c.mu.Unlock()
			go func() { io.Copy(out, in); out.Close() }()
			go func() { io.Copy(in, out); in.Close() }()
		}
	}()
	return c
}

func (c *cutter) cut() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, n := range c.conns {
		n.Close()
	}
	c.conns = nil
}

// viaSSH marks sc's route as an SSH tunnel's.
func viaSSH(sc *db.ServerConn) *db.ServerConn {
	sc.Opts.SSH = &config.SSHSettings{Host: "bastion.example.com", Port: 22, User: "jump", Auth: config.SSHAuthPassword}
	return sc
}

// Restore refuses an SSH connection before it creates a database the tool
// could not fill (D161: the other tools refuse at run time).
func TestSSHToolRefusalEntryPoints(t *testing.T) {
	t.Run("tui", func(t *testing.T) {
		fx := newRestoreFixture(t, pgmo.PostgreSQL18, "app")
		viaSSH(fx.d.sc)
		fx.d.validate()
		if fx.d.status != db.ErrToolsDirectOnly.Error() || !fx.d.statusErr {
			t.Errorf("Restore validate: %q", fx.d.status)
		}
		fx.d.setStatusMsg("", false)
		fx.d.startRestore()
		drainUntil(t, fx.a, func() bool { return true }, "the restore")
		if fx.d.status != db.ErrToolsDirectOnly.Error() || len(fx.runs) != 0 || len(fx.a.tasks.All()) != 0 {
			t.Errorf("Restore start: %q, runs %d", fx.d.status, len(fx.runs))
		}
	})
}

// The Backup and Globals dialogs' command-line view (Validate) asks the
// connection for the tool's options as a run does: on SSH it shows the
// refusal, never a command line.
func TestSSHToolCommandLinesRefuse(t *testing.T) {
	t.Run("backup", func(t *testing.T) {
		_, d, _ := backupFixture(t, nil)
		viaSSH(d.sc)
		if _, cl, err := d.commandLine(); !errors.Is(err, db.ErrToolsDirectOnly) || cl != "" {
			t.Errorf("command line %q, %v; want db.ErrToolsDirectOnly", cl, err)
		}
	})
	t.Run("globals", func(t *testing.T) {
		sc, _ := opFake(t)
		_, d, _ := globalsFixture(t, sc)
		viaSSH(d.sc)
		if _, cl, err := d.commandLine(); !errors.Is(err, db.ErrToolsDirectOnly) || cl != "" {
			t.Errorf("command line %q, %v; want db.ErrToolsDirectOnly", cl, err)
		}
	})
}

// Analyze reads the archive with the local pg_restore: it stays available
// on an SSH connection.
func TestSSHRestoreAnalyzeStaysLocal(t *testing.T) {
	fx := newRestoreFixture(t, pgmo.PostgreSQL18, "app")
	viaSSH(fx.d.sc)
	fx.d.analyze()
	drainUntil(t, fx.a, func() bool { return fx.d.mode == restoreModeInspect }, "the archive's information")
	if fx.d.archive == nil || fx.d.archive.Database != "app" {
		t.Fatalf("archive %+v, status %q", fx.d.archive, fx.d.status)
	}
}

// Past the open-time refusals, each run site asks the connection for the
// tool's options: an SSH connection has none, so nothing launches (a launch
// of the missing path would fail otherwise).
func TestSSHToolRunSitesRefuse(t *testing.T) {
	sc, _ := opFake(t)
	viaSSH(sc)
	c := &dump.Client{Path: "must-not-execute", Major: 99, Version: "99.1"}
	ctx := t.Context()
	runs := map[string]func() error{
		"backup": func() error { _, err := runDump(ctx, c, sc, "appdb", dump.DumpOptions{}); return err },
		"backup excludes": func() error {
			_, err := unmatchedExcludes(ctx, c, sc, "appdb", dump.DumpOptions{ExcludeSchemas: []string{"x"}})
			return err
		},
		"globals":          func() error { _, err := runGlobals(ctx, c, sc, dump.GlobalsOptions{}); return err },
		"restore":          func() error { _, err := runRestore(ctx, c, sc, "appdb", dump.RestoreOptions{}); return err },
		"generate scripts": func() error { _, err := runPgDump(ctx, c, sc, "appdb", dump.SchemaOptions{}); return err },
	}
	for name, run := range runs {
		if err := run(); !errors.Is(err, db.ErrToolsDirectOnly) {
			t.Errorf("%s: %v, want db.ErrToolsDirectOnly", name, err)
		}
	}
}
