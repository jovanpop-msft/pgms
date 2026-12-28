//go:build livedb

package tui

import (
	"context"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
)

// Deleting several objects with CASCADE goes on past one an earlier drop of
// the batch took, whatever the server's error for it.
func TestLiveDeleteGoesOnPastWhatItsCascadeTook(t *testing.T) {
	if *livedb == "" {
		t.Skip("no -livedb")
	}
	o, err := pgmo.ParseConnectionString(*livedb)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	sc, err := db.Connect(ctx, config.Connection{
		Host: o.Host, Port: o.Port, Database: o.Database, User: o.User,
		Service: o.Service, SSLMode: o.SSLMode, SSLRootCert: o.SSLRootCert,
	}, db.RoleExplorer)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sc.Close)
	var database string // -livedb may leave it to a service
	if err := sc.Server.Pool().QueryRow(ctx, "SELECT current_database()").Scan(&database); err != nil {
		t.Fatal(err)
	}
	s := fmt.Sprintf("pgms_test_%08x", rand.Uint32())
	exec := func(ctx context.Context, sql string) {
		t.Helper()
		if _, err := sc.Server.Pool().Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(ctx, "CREATE SCHEMA "+s)
	t.Cleanup(func() { exec(context.Background(), "DROP SCHEMA "+s+" CASCADE") })
	exec(ctx, fmt.Sprintf(`
		CREATE VIEW %[1]s.v1 AS SELECT 1 AS a; CREATE VIEW %[1]s.v2 AS SELECT * FROM %[1]s.v1; CREATE VIEW %[1]s.v3 AS SELECT 1 AS a;
		CREATE TABLE %[1]s.t (a int, b int GENERATED ALWAYS AS (a * 2) STORED, c int,
			id int CONSTRAINT pk PRIMARY KEY, p int CONSTRAINT fk REFERENCES %[1]s.t, CONSTRAINT ck CHECK (id > 0));
		CREATE FUNCTION %[1]s.f1() RETURNS int IMMUTABLE LANGUAGE sql AS 'SELECT 1';
		CREATE FUNCTION %[1]s.f2() RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT %[1]s.f1(); END;
		CREATE FUNCTION %[1]s.f3() RETURNS int LANGUAGE sql AS 'SELECT 1'`, s))
	for _, c := range []struct {
		typ   NodeType
		table string
		names []string
	}{
		{NodeView, "", []string{"v1", "v2", "v3"}},
		{NodeColumn, "t", []string{"a", "b", "c"}},
		{NodeConstraint, "t", []string{"pk", "fk", "ck"}},
		{NodeFunction, "", []string{"f1", "f2", "f3"}},
	} {
		a := newTestApp()
		var objs []nodeData
		var ops []*objectOp
		for _, name := range c.names {
			n := nodeData{Type: c.typ, DBName: database, Schema: s, Table: c.table, Name: name}
			objs, ops = append(objs, n), append(ops, objectOpFor(n))
		}
		a.statusText = ""
		a.runDeletes(sc, objs, ops, true, func() {})
		drainUntil(t, a, func() bool { return a.statusText != "" }, "the deletes")
		if a.statusText != "Deleted 3 objects" {
			t.Errorf("%v: status %q", c.names, a.statusText)
		}
	}
}
