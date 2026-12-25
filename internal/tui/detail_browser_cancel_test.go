package tui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/radix29/pgmo/pgmotest"
	dbconn "github.com/radix29/pgms/internal/db"
)

// A Details fetch the user moved on from is cancelled, so its reads stop
// taking pool connections, and nothing it produces is shown or cached. The
// listing is held (pgmotest.Hold) so the test acts while it is genuinely in
// flight; the cancel ends it with the server's 57014, which must not be
// cached either.

const tablesListMatch = "FROM pg_catalog.pg_class c\nJOIN"

// heldTables is a connection whose table listings wait for release, and the
// Tables folder node on it.
func heldTables(t *testing.T) (*pgmotest.Fake, *dbconn.ServerConn, *explorerNode, chan struct{}) {
	t.Helper()
	f := pgmotest.New(t)
	gate := make(chan struct{})
	f.On(tablesListMatch, pgmotest.Hold(gate, rowsOf(tableTypes, tableRow("app", "orders", "", false))))
	f.On("pg_total_relation_size", pgmotest.Fail(errors.New("no sizes in this test")))
	sc := &dbconn.ServerConn{Server: f.Server()}
	folder := &explorerNode{label: "Tables", data: nodeData{Type: NodeTables, DBName: pgmotest.DefaultDatabase, conn: sc}}
	return f, sc, folder, gate
}

// readContext is the context of the first read matching want, once it has
// reached the fake.
func readContext(f *pgmotest.Fake, want string) (context.Context, bool) {
	for _, q := range f.Queries() {
		if q.Kind == pgmotest.KindQuery && strings.Contains(q.Text, want) {
			return q.Ctx, true
		}
	}
	return nil, false
}

// settleDetails drains the UI queue for a while, for a test waiting on a post
// that is supposed to change nothing — there is no condition to wait for.
func settleDetails(a *App) {
	for deadline := time.Now().Add(200 * time.Millisecond); time.Now().Before(deadline); {
		a.drainPending()
		time.Sleep(time.Millisecond)
	}
}

func TestMovingOnCancelsTheSupersededDetailFetch(t *testing.T) {
	f, _, tables, gate := heldTables(t)
	released := false
	release := func() {
		if !released {
			released = true
			close(gate)
		}
	}
	defer release()
	a := newTestApp()
	a.detailBrowser = a.newDetailBrowser()
	db := a.detailBrowser
	leaf, _ := newConnectedNode("my_col")

	db.ShowNodeDetails(a, tables)
	drainUntil(t, a, func() bool { _, ok := readContext(f, tablesListMatch); return ok }, "the tables read to reach the server")
	ctx, _ := readContext(f, tablesListMatch)
	if err := ctx.Err(); err != nil {
		t.Fatalf("the tables read was cancelled while it was still the current one: %v", err)
	}

	db.ShowNodeDetails(a, leaf)
	if ctx.Err() == nil {
		t.Error("the superseded tables read is still running against the server")
	}
	drainUntil(t, a, func() bool { r := db.grid.Row(0); return len(r) == 2 && r[1] == "my_col" }, "the leaf's details to show")

	release()
	settleDetails(a)
	if _, ok := db.cache[tables]; ok {
		t.Error("the cancelled fetch's result was cached")
	}
	if r := db.grid.Row(0); len(r) != 2 || r[1] != "my_col" {
		t.Errorf("grid row 0 = %v, want the leaf's details still showing", r)
	}

	// Back on Tables it is fetched afresh, and this time it lands and is cached.
	db.ShowNodeDetails(a, tables)
	if got := db.grid.Status(); got != "Loading..." {
		t.Errorf("status = %q, want a fresh fetch for the node whose fetch was cancelled", got)
	}
	drainUntil(t, a, func() bool { _, ok := db.cache[tables]; return ok }, "the refetch to be cached")
	if !db.run.Idle() {
		t.Error("a fetch that landed kept its context registered")
	}
}

// Invalidate on the node on screen, PurgeConn on its connection and Forget
// of it (a Reload retiring it) each cancel the fetch in flight.
func TestTheFetchInFlightIsCancelledWhenItsNodeGoes(t *testing.T) {
	for name, act := range map[string]func(a *App, sc *dbconn.ServerConn, n *explorerNode){
		"Invalidate": func(a *App, _ *dbconn.ServerConn, n *explorerNode) { a.detailBrowser.Invalidate(a, n) },
		"PurgeConn":  func(a *App, sc *dbconn.ServerConn, _ *explorerNode) { a.detailBrowser.PurgeConn(sc) },
		"Forget":     func(a *App, _ *dbconn.ServerConn, n *explorerNode) { a.detailBrowser.Forget([]*explorerNode{n}) },
	} {
		t.Run(name, func(t *testing.T) {
			f, sc, tables, gate := heldTables(t)
			defer close(gate)
			a := newTestApp()
			a.detailBrowser = a.newDetailBrowser()
			a.detailBrowser.ShowNodeDetails(a, tables)
			drainUntil(t, a, func() bool { _, ok := readContext(f, tablesListMatch); return ok }, "the tables read to reach the server")
			ctx, _ := readContext(f, tablesListMatch)

			a.detailBrowser.Forget([]*explorerNode{{label: "unrelated"}})
			if ctx.Err() != nil {
				t.Fatal("forgetting another node cancelled this one's fetch")
			}
			act(a, sc, tables)
			if ctx.Err() == nil {
				t.Errorf("%s left the fetch running", name)
			}
		})
	}
}

// PurgeConn supersedes the run it stops, not merely cancels it: the run
// belongs to a connection being torn down, and a result already on its way
// would paint the disconnected server's rows over whatever is displayed.
// The divergence (the run on the purged connection, the pane on another) is
// not reachable today, as ShowNodeDetails assigns currentNode in the call
// that begins the run; it is pinned so nothing rests on that invariant.
func TestPurgeConnSupersedesTheRunItStops(t *testing.T) {
	a := newTestApp()
	a.detailBrowser = a.newDetailBrowser()
	db := a.detailBrowser

	scGone, scOther := &dbconn.ServerConn{}, &dbconn.ServerConn{}
	gone := &explorerNode{label: "Tables", data: nodeData{Type: NodeTables, conn: scGone}}
	other := &explorerNode{label: "Tables", data: nodeData{Type: NodeTables, conn: scOther}}
	_, token := db.run.begin(context.Background(), gone)
	db.currentNode = other

	db.PurgeConn(scGone)
	if db.run.Done(token) {
		t.Error("the purged run is still current, so its result would paint the disconnected server's rows over the pane")
	}
	if db.currentNode != other {
		t.Error("PurgeConn cleared the node belonging to the connection that is still up")
	}
}
