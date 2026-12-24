//go:build livedb

package tui

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/scripting"
)

// Delete, Rename and Move to Schema on a relation's parts, a sequence and a type
// are withheld exactly where the server refuses them: each is run on every one,
// in a transaction rolled back. Run as TestLiveUsedBy.
func TestLiveRefusedActionsWithheld(t *testing.T) {
	if *livedb == "" {
		t.Skip("no -livedb")
	}
	o, err := pgmo.ParseConnectionString(*livedb)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	sc, err := db.Connect(ctx, config.Connection{
		Host: o.Host, Port: o.Port, Database: o.Database, User: o.User,
		Service: o.Service, SSLMode: o.SSLMode, SSLRootCert: o.SSLRootCert,
	}, db.RoleExplorer)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sc.Close)
	pool := sc.Server.Pool()
	schema := fmt.Sprintf("pgms_test_%08x", rand.Uint32())
	if _, err := pool.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	if _, err := pool.Exec(ctx, strings.ReplaceAll(`
		CREATE FUNCTION @.tf() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RETURN new; END$$;
		CREATE TABLE @.r (x int PRIMARY KEY);
		CREATE TABLE @.p (a int NOT NULL PRIMARY KEY, b int CONSTRAINT ck CHECK (b > 0), c int REFERENCES @.r,
			UNIQUE (a, b)) PARTITION BY RANGE (a);
		CREATE INDEX pi ON @.p (b);
		CREATE TRIGGER tg AFTER INSERT ON @.p FOR EACH ROW EXECUTE FUNCTION @.tf();
		CREATE TABLE @.p1 PARTITION OF @.p (CONSTRAINT own CHECK (c > 0)) FOR VALUES FROM (0) TO (10);
		CREATE INDEX own_i ON @.p1 (c);
		CREATE TRIGGER own_t AFTER INSERT ON @.p1 FOR EACH ROW EXECUTE FUNCTION @.tf();
		CREATE TABLE @.ip (a int CONSTRAINT ick CHECK (a > 0), b int NOT NULL);
		CREATE TABLE @.ic (z int) INHERITS (@.ip);
		CREATE TABLE @.ic2 (a int CONSTRAINT ick CHECK (a > 0), b int NOT NULL, z int);
		ALTER TABLE @.ic2 INHERIT @.ip;
		CREATE TYPE @.ty AS (q int, w text);
		CREATE TABLE @.tt OF @.ty (PRIMARY KEY (q));
		CREATE TABLE @.se (i int GENERATED ALWAYS AS IDENTITY, s serial);
		CREATE SEQUENCE @.free;
		CREATE TYPE @.rg AS RANGE (SUBTYPE = int);
		CREATE TYPE @.shell`, "@", schema)); err != nil {
		t.Fatal(err)
	}
	l, dbName, undo, withheld := loaderCtx{ctx: ctx, sc: sc}, sc.Server.CurrentDatabase(), errors.New("undo"), 0
	check := func(n *explorerNode) {
		if f, ok := scriptFamilies[n.data.Type]; ok {
			_, err := scripting.For(f.family, scripting.Create)(ctx, sc.Server, scriptTarget(n.data))
			if (err != nil) != (n.data.NoScript != "") {
				t.Errorf("%s %s: script withheld %q, pgmo says %v", n.data.Table, n.label, n.data.NoScript, err)
			}
		}
		op := objectOpFor(n.data)
		acts := map[objectAction]func(context.Context) error{
			actionDelete: func(ctx context.Context) error { return op.drop(ctx, sc, n.data, true) },
			actionRename: func(ctx context.Context) error { return op.rename(ctx, sc, n.data, "renamed") },
		}
		if op.move != nil {
			acts[actionMove] = func(ctx context.Context) error { return op.move(ctx, sc, n.data, "public") }
		}
		for act, run := range acts {
			err := sc.Server.InTransaction(ctx, func(ctx context.Context) error {
				if err := run(ctx); err != nil {
					return err
				}
				return undo
			})
			why := objectWithheld(sc, n.data, act)
			if why != "" {
				withheld++
			}
			if refused := !errors.Is(err, undo); refused != (why != "") {
				t.Errorf("%s %s, action %v: withheld %q, the server says %v", n.data.Table, n.label, act, why, err)
			}
		}
	}
	for _, rel := range []string{"r", "p", "p1", "ip", "ic", "ic2", "tt"} {
		for folderType, load := range map[NodeType]childLoader{
			NodeColumns: loadColumnsChildren, NodeConstraints: loadConstraintsChildren,
			NodeIndexes: loadIndexesChildren, NodeTriggers: loadTriggersChildren,
		} {
			folder := l.folder(folderType, dbName)
			folder.data.Schema, folder.data.Name, folder.data.Relation = schema, rel, NodeTable
			parts, err := load(l, folder)
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range parts {
				if rel == "p" && n.data.Type == NodeColumn && n.data.Name == "a" {
					continue // the partition key: refused, with nothing here to tell it
				}
				check(n)
			}
		}
	}
	for _, folderType := range []NodeType{NodeSequences, NodeDataTypes} {
		nodes, err := childLoaders[folderType](l, l.folder(folderType, dbName))
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range nodes {
			if n.data.Schema == schema {
				check(n)
			}
		}
	}
	if withheld == 0 {
		t.Error("nothing was withheld")
	}
}
