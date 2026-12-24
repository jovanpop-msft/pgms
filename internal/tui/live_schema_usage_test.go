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
	"github.com/radix29/pgms/internal/maintenance"
)

// eachSchemaUsage runs check on a connection as a role that is not a superuser
// and owns the database name (the role's name too), first as it is, then as a
// member of each predefined role that might make up for USAGE. The database has
// objects run once in each of five schemas (@), as the superuser, and again as
// the role, who % names: used and kept, which the role may use, closed and own,
// which it may not, and fixed, which it may use but not create in. It owns kept
// and own, and may create in all but fixed.
func eachSchemaUsage(t *testing.T, objects string, check func(t *testing.T, ctx context.Context, sc *db.ServerConn, name string)) {
	t.Helper()
	if *livedb == "" {
		t.Skip("no -livedb")
	}
	o, err := pgmo.ParseConnectionString(*livedb)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	connect := func(t *testing.T, database, props string) *db.ServerConn {
		t.Helper()
		sc, err := db.Connect(ctx, config.Connection{
			Host: o.Host, Port: o.Port, Database: database, User: o.User,
			Service: o.Service, SSLMode: o.SSLMode, SSLRootCert: o.SSLRootCert, ExtraProperties: props,
		}, db.RoleExplorer)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(sc.Close)
		return sc
	}
	name := fmt.Sprintf("pgms_test_%08x", rand.Uint32())
	admin := connect(t, o.Database, "")
	exec := func(sc *db.ServerConn, sql string) {
		t.Helper()
		if _, err := sc.Server.Pool().Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	drop := func(what string) {
		t.Cleanup(func() {
			if _, err := admin.Server.Pool().Exec(context.Background(), "DROP "+what); err != nil {
				t.Error(err)
			}
		})
	}
	exec(admin, "CREATE ROLE "+name+" NOLOGIN")
	drop("ROLE " + name)
	exec(admin, "CREATE DATABASE "+name+" OWNER "+name)
	drop("DATABASE " + name + " WITH (FORCE)")
	super := connect(t, name, "")
	exec(super, "CREATE SCHEMA dest; GRANT ALL ON SCHEMA dest TO PUBLIC; CREATE FOREIGN DATA WRAPPER w; "+
		"CREATE SERVER s FOREIGN DATA WRAPPER w; GRANT USAGE ON FOREIGN SERVER s TO PUBLIC")
	for _, schema := range []string{"used", "kept", "closed", "own", "fixed"} {
		in := func(owner string) string {
			return strings.NewReplacer("@", schema, "%", owner).Replace(objects)
		}
		exec(super, "CREATE SCHEMA "+schema+"; GRANT ALL ON SCHEMA "+schema+" TO PUBLIC; "+
			in("theirs")+"; SET ROLE "+name+"; "+in("mine")+"; RESET ROLE")
	}
	exec(super, "ALTER SCHEMA kept OWNER TO "+name+"; ALTER SCHEMA own OWNER TO "+name+
		"; REVOKE USAGE ON SCHEMA closed, own FROM PUBLIC, "+name+"; REVOKE CREATE ON SCHEMA fixed FROM PUBLIC")

	for _, member := range []string{"", "pg_read_all_data", "pg_write_all_data", "pg_maintain"} {
		if member == "pg_maintain" && admin.Server.Version() < pgmo.PostgreSQL17 {
			continue
		}
		t.Run("member of "+member, func(t *testing.T) {
			if member != "" {
				exec(admin, "GRANT "+member+" TO "+name)
				defer exec(admin, "REVOKE "+member+" FROM "+name)
			}
			sc := connect(t, name, "role="+name)
			if c := sc.Capabilities(); !c.Probed() || c.Role != name || c.IsSuperuser() {
				t.Fatalf("probed as %+v, want %s", c, name)
			}
			check(t, ctx, sc, name)
		})
	}
}

// The Maintenance cascade is offered exactly where the server runs it: each
// command is run on every table, view and index of eachSchemaUsage's schemas.
// Run as TestLiveUsedBy.
func TestLiveMaintenanceGate(t *testing.T) {
	eachSchemaUsage(t, `CREATE TABLE @.% (a int PRIMARY KEY);
		CREATE MATERIALIZED VIEW @.v_% AS SELECT 1 AS a;
		CREATE UNIQUE INDEX ON @.v_% (a)`, func(t *testing.T, ctx context.Context, sc *db.ServerConn, name string) {
		l := loaderCtx{ctx: ctx, sc: sc}
		dbNode := &explorerNode{data: nodeData{Type: NodeDatabase, Name: name, DBName: name, Owner: name}}
		var nodes []*explorerNode
		list := func(load childLoader, folder *explorerNode) []*explorerNode {
			t.Helper()
			items, err := load(l, folder)
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range items {
				n.Parent = dbNode
				if _, ok := maintenanceTarget(n.data); ok {
					nodes = append(nodes, n)
				}
			}
			return items
		}
		for _, folderType := range []NodeType{NodeTables, NodeMaterializedViews} {
			for _, n := range list(childLoaders[folderType], l.folder(folderType, name)) {
				if _, ok := maintenanceTarget(n.data); !ok {
					continue
				}
				folder := l.folder(NodeIndexes, name)
				folder.data.Schema, folder.data.Name, folder.data.Relation = n.data.Schema, n.data.Name, n.data.Type
				list(loadIndexesChildren, folder)
			}
		}
		ran := map[bool]int{}
		for _, n := range nodes {
			target, _ := maintenanceTarget(n.data)
			for _, group := range maintenanceVerbsFor(n.data) {
				for _, v := range group {
					op := v.op
					op.Target = target
					res, err := maintenance.Run(ctx, sc.Server, op, 0, nil)
					notices := strings.Join(res.Notices, "; ")
					ok := err == nil && !strings.Contains(notices, "skipping it")
					ran[ok]++
					if offered := maintenanceAllowed(n, op); offered != ok {
						t.Errorf("%s of %s: offered %v, the server says %v %q", op.Statement(), target.Object(), offered, err, notices)
					}
				}
			}
		}
		if ran[true] == 0 || len(nodes) != 40 {
			t.Errorf("%d nodes, %d commands run and %d refused; want 40 nodes and some run", len(nodes), ran[true], ran[false])
		}
	})
}

// Delete, Rename and Move to Schema are offered exactly where the server takes
// them: each is run on an object of every kind in a schema, and on a table's
// parts, in a transaction rolled back. Run as TestLiveUsedBy.
func TestLiveObjectOpsGate(t *testing.T) {
	eachSchemaUsage(t, `CREATE FUNCTION @.tf_%() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RETURN new; END$$;
		CREATE TABLE @.t_% (a int CONSTRAINT ck_% CHECK (a > 0), b int);
		CREATE INDEX i_% ON @.t_% (a);
		CREATE TRIGGER tg AFTER INSERT ON @.t_% FOR EACH ROW EXECUTE FUNCTION @.tf_%();
		CREATE POLICY po ON @.t_%;
		CREATE RULE ru AS ON DELETE TO @.t_% DO ALSO NOTHING;
		CREATE STATISTICS @.st_% ON a, b FROM @.t_%;
		CREATE VIEW @.v_% AS SELECT 1 AS a;
		CREATE MATERIALIZED VIEW @.m_% AS SELECT 1 AS a;
		CREATE FOREIGN TABLE @.f_% (a int) SERVER s;
		CREATE PROCEDURE @.p_%() LANGUAGE sql AS 'SELECT 1';
		CREATE AGGREGATE @.a_%(int) (SFUNC = int4pl, STYPE = int);
		CREATE SEQUENCE @.s_%;
		CREATE TYPE @.e_% AS ENUM ('x');
		CREATE DOMAIN @.d_% AS int`, func(t *testing.T, ctx context.Context, sc *db.ServerConn, name string) {
		l := loaderCtx{ctx: ctx, sc: sc}
		undo, kinds, ran := errors.New("undo"), map[NodeType]bool{}, map[bool]int{}
		check := func(n *explorerNode) {
			if n.data.Schema == "" || !namedInSchema(n.data.Type) {
				return // a System folder
			}
			kinds[n.data.Type] = true
			op := objectOpFor(n.data)
			acts := map[objectAction]func(context.Context) error{
				actionDelete: func(ctx context.Context) error { return op.drop(ctx, sc, n.data, true) },
			}
			if op.rename != nil {
				acts[actionRename] = func(ctx context.Context) error { return op.rename(ctx, sc, n.data, "renamed") }
			}
			if op.move != nil {
				acts[actionMove] = func(ctx context.Context) error { return op.move(ctx, sc, n.data, "dest") }
			}
			for act, run := range acts {
				err := sc.Server.InTransaction(ctx, func(ctx context.Context) error {
					if err := run(ctx); err != nil {
						return err
					}
					return undo
				})
				ok := errors.Is(err, undo)
				ran[ok]++
				if offered := objectAllowed(sc, n.data, act); offered != ok {
					t.Errorf("%s %s, action %v: offered %v, the server says %v", nodeTypeName(n.data.Type), objectDataName(n.data), act, offered, err)
				}
			}
		}
		list := func(load childLoader, folder *explorerNode) []*explorerNode {
			t.Helper()
			items, err := load(l, folder)
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range items {
				check(n)
			}
			return items
		}
		for _, folderType := range []NodeType{NodeTables, NodeViews, NodeMaterializedViews, NodeForeignTables, NodeFunctions,
			NodeProcedures, NodeAggregates, NodeSequences, NodeDataTypes, NodeDomains} {
			for _, n := range list(childLoaders[folderType], l.folder(folderType, name)) {
				if n.data.Type != NodeTable {
					continue
				}
				for _, parts := range []NodeType{NodeColumns, NodeConstraints, NodeIndexes, NodeTriggers, NodePolicies, NodeRules, NodeStatistics} {
					folder := l.folder(parts, name)
					folder.data.Schema, folder.data.Name, folder.data.Relation = n.data.Schema, n.data.Name, NodeTable
					list(childLoaders[parts], folder)
				}
			}
		}
		for typ := range objectOps {
			if namedInSchema(typ) && !kinds[typ] {
				t.Errorf("no %s was tried", nodeTypeName(typ))
			}
		}
		if ran[true] == 0 || ran[false] == 0 {
			t.Errorf("%d actions taken and %d refused; want some of each", ran[true], ran[false])
		}
	})
}
