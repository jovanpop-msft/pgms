//go:build livedb

package scripting

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
)

// livedb is a libpq connection string naming a lab cluster by service
// (docs/verification.md § Credentials in tests): -livedb 'service=pg18'.
var livedb = flag.String("livedb", "", "libpq connection string of a live cluster (service=NAME)")

// placeholder is one <name, type,> token of a template; the
// <Search Conditions,,>-style ones have no type.
var placeholder = regexp.MustCompile(`<([^<>,]*), ([^<>]*),>|<[A-Z][A-Za-z ]*,,>`)

// fill makes a template runnable: each typed placeholder becomes '1' of its
// type, a search condition false.
func fill(text string) string {
	return placeholder.ReplaceAllStringFunc(text, func(m string) string {
		if m == "<Search Conditions,,>" {
			return "false"
		}
		return "'1'::" + placeholder.FindStringSubmatch(m)[2]
	})
}

// liveFixture is the source database's objects, one or more of every
// family, created by the statements in order.
var liveFixture = []string{
	`CREATE SCHEMA app`,
	`CREATE SCHEMA s2`,
	`CREATE EXTENSION citext SCHEMA public`,
	`CREATE TYPE app.mood AS ENUM ('sad', 'ok')`,
	`CREATE DOMAIN app.dom AS integer CHECK (VALUE > 0)`,
	`CREATE FUNCTION app.tf() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NEW; END'`,
	`CREATE FUNCTION app.etf() RETURNS event_trigger LANGUAGE plpgsql AS 'BEGIN END'`,
	`CREATE FUNCTION app.f(a integer) RETURNS integer LANGUAGE sql AS 'SELECT $1'`,
	`CREATE FUNCTION app.f(a text) RETURNS text LANGUAGE sql AS 'SELECT $1'`,
	`CREATE AGGREGATE app.agg(integer) (SFUNC = int4pl, STYPE = integer)`,
	`CREATE PROCEDURE app.p(a integer, INOUT b text, OUT c integer) LANGUAGE plpgsql AS 'BEGIN c := a; END'`,
	`CREATE SEQUENCE app.seq`,
	`CREATE TABLE app.t (id integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY, a integer, b text,
		CONSTRAINT t_a_check CHECK (a > 0))`,
	`CREATE INDEX t_a_idx ON app.t (a)`,
	`CREATE TRIGGER t_trg BEFORE INSERT ON app.t FOR EACH ROW EXECUTE FUNCTION app.tf()`,
	`CREATE POLICY t_pol ON app.t USING (a > 0)`,
	`CREATE RULE t_rule AS ON UPDATE TO app.t DO ALSO NOTIFY t_changed`,
	`CREATE STATISTICS app.t_st ON a, b FROM app.t`,
	`CREATE TABLE app.vt (a integer, b text)`,
	`CREATE VIEW app.v AS SELECT a, b FROM app.vt`,
	`CREATE MATERIALIZED VIEW app.m AS SELECT 1 AS a`,
	`CREATE UNIQUE INDEX m_a_idx ON app.m (a)`,
	`CREATE FOREIGN DATA WRAPPER w`,
	`CREATE FOREIGN DATA WRAPPER w2`,
	`CREATE SERVER srv FOREIGN DATA WRAPPER w2`,
	`CREATE SERVER srv2 FOREIGN DATA WRAPPER w2 OPTIONS (host 'h')`,
	`CREATE USER MAPPING FOR PUBLIC SERVER srv OPTIONS (user 'remote')`,
	`CREATE FOREIGN TABLE app.ft (a integer) SERVER srv`,
	`CREATE EVENT TRIGGER et ON ddl_command_start EXECUTE FUNCTION app.etf()`,
}

// TestLiveScripting drives every family's every verb against a throwaway
// database, through a Server connected to postgres (each database's own
// pool, as Object Explorer reads it):
//
//   - the CREATE scripts of one object of every database family, in
//     dependency order, apply cleanly to a new, empty database (P10's exit);
//   - each leaf object's ALTER, DROP and DROP And CREATE apply in the source
//     database, in a transaction rolled back;
//   - each template runs there with its placeholders filled in, rolled back;
//   - each maintenance script runs there, outside a transaction, as VACUUM
//     must.
func TestLiveScripting(t *testing.T) {
	if *livedb == "" {
		t.Skip("no -livedb")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	stamp := time.Now().UnixNano()
	src, empty := fmt.Sprintf("pgms_live_script_%d", stamp), fmt.Sprintf("pgms_live_script_%d_empty", stamp)
	role := fmt.Sprintf("pgms_live_script_%d_r", stamp)
	q := pgsql.QuoteIdent

	connect := func(db string) *pgx.Conn {
		t.Helper()
		cfg, err := pgx.ParseConfig(*livedb)
		if err != nil {
			t.Fatal(err)
		}
		if db != "" {
			cfg.Database = db
		}
		conn, err := pgx.ConnectConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close(context.Background()) })
		return conn
	}
	exec := func(conn *pgx.Conn, stmts ...string) {
		t.Helper()
		for _, s := range stmts {
			if _, err := conn.Exec(ctx, s); err != nil {
				t.Fatalf("%s: %v", s, err)
			}
		}
	}
	admin := connect("postgres")
	t.Cleanup(func() {
		bg := context.Background()
		for _, s := range []string{"DROP DATABASE IF EXISTS " + q(src) + " WITH (FORCE)",
			"DROP DATABASE IF EXISTS " + q(empty) + " WITH (FORCE)", "DROP ROLE IF EXISTS " + q(role)} {
			if _, err := admin.Exec(bg, s); err != nil {
				t.Errorf("%s: %v", s, err)
			}
		}
	})
	exec(admin, "CREATE DATABASE "+q(src), "CREATE DATABASE "+q(empty), "CREATE ROLE "+q(role)+" NOLOGIN")
	conn := connect(src)
	exec(conn, liveFixture...)

	o, err := pgmo.ParseConnectionString(*livedb)
	if err != nil {
		t.Fatal(err)
	}
	o.Database = "postgres"
	srv, err := pgmo.Connect(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	script := func(f Family, v Verb, tg Target) string {
		t.Helper()
		text, err := Script(ctx, srv, f, v, tg)
		if err != nil {
			t.Fatalf("script %d/%d %+v: %v", f, v, tg, err)
		}
		return text
	}
	obj := func(schema, name string) Target { return Target{DBName: src, Schema: schema, Name: name} }
	part := func(name string) Target { return Target{DBName: src, Schema: "app", Name: name, TableName: "t"} }
	fInt := Target{DBName: src, Schema: "app", Name: "f", Args: []pgmo.OID{23}}
	mapping := Target{DBName: src, TableName: "srv"} // PUBLIC's

	// P10's exit: the CREATE scripts replay into an empty database. A
	// table's script carries its parts.
	emptyConn := connect(empty)
	for _, c := range []struct {
		f  Family
		tg Target
	}{
		{Schema, obj("", "app")}, {Schema, obj("", "s2")},
		{Extension, obj("", "citext")},
		{Type, obj("app", "mood")}, {Domain, obj("app", "dom")},
		{Function, obj("app", "tf")}, {Function, obj("app", "etf")},
		{Function, fInt}, {Function, Target{DBName: src, Schema: "app", Name: "f", Args: []pgmo.OID{25}}},
		{Aggregate, obj("app", "agg")}, {Procedure, obj("app", "p")},
		{Sequence, obj("app", "seq")}, {Table, obj("app", "t")}, {Table, obj("app", "vt")},
		{View, obj("app", "v")}, {MaterializedView, obj("app", "m")},
		{ForeignDataWrapper, obj("", "w")}, {ForeignDataWrapper, obj("", "w2")},
		{ForeignServer, obj("", "srv")}, {ForeignServer, obj("", "srv2")}, {UserMapping, mapping},
		{ForeignTable, obj("app", "ft")},
		{EventTrigger, obj("", "et")},
	} {
		text := script(c.f, Create, c.tg)
		if _, err := emptyConn.Exec(ctx, text); err != nil {
			t.Errorf("CREATE of %d %+v into the empty database: %v\n%s", c.f, c.tg, err, text)
		}
	}

	// Each leaf's ALTER, DROP and DROP And CREATE, rolled back.
	rolledBack := func(what, text string) {
		t.Helper()
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, text); err != nil {
			t.Errorf("%s: %v\n%s", what, err, text)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	leaves := []struct {
		f  Family
		tg Target
	}{
		{Schema, obj("", "s2")}, {Extension, obj("", "citext")},
		{Type, obj("app", "mood")}, {Domain, obj("app", "dom")},
		{Function, fInt}, {Aggregate, obj("app", "agg")}, {Procedure, obj("app", "p")},
		{Sequence, obj("app", "seq")}, {Table, obj("app", "t")},
		{View, obj("app", "v")}, {MaterializedView, obj("app", "m")},
		{ForeignDataWrapper, obj("", "w")}, {ForeignServer, obj("", "srv2")}, {UserMapping, mapping},
		{ForeignTable, obj("app", "ft")},
		{EventTrigger, obj("", "et")},
		{Role, Target{Name: role}},
		{Constraint, part("t_a_check")}, {Index, part("t_a_idx")}, {Trigger, part("t_trg")},
		{Policy, part("t_pol")}, {Rule, part("t_rule")}, {Statistic, obj("app", "t_st")},
	}
	for _, c := range leaves {
		for _, v := range []Verb{Alter, Drop, DropAndCreate} {
			if For(c.f, v) == nil {
				continue
			}
			text := script(c.f, v, c.tg)
			if v == Alter && !strings.Contains(text, "CREATE OR REPLACE") {
				t.Errorf("ALTER of %d %+v has no CREATE OR REPLACE:\n%s", c.f, c.tg, text)
			}
			rolledBack(fmt.Sprintf("%d/%d %+v", c.f, v, c.tg), text)
		}
	}

	// The database's own scripts run outside a transaction block, on
	// another database: read, not run.
	for v, want := range map[Verb]string{Create: "CREATE DATABASE " + q(src), Drop: "DROP DATABASE " + q(src)} {
		if text := script(Database, v, Target{DBName: src}); !strings.Contains(text, want) {
			t.Errorf("database %d = %s, want it to hold %s", v, text, want)
		}
	}

	// The templates, filled in and rolled back. A foreign table's need a
	// wrapper with a handler to run: read only.
	for _, c := range []struct {
		f  Family
		v  Verb
		tg Target
	}{
		{Table, Select, obj("app", "t")}, {Table, Insert, obj("app", "t")},
		{Table, Update, obj("app", "t")}, {Table, Delete, obj("app", "t")},
		{View, Select, obj("app", "v")}, {View, Insert, obj("app", "v")},
		{View, Update, obj("app", "v")}, {View, Delete, obj("app", "v")},
		{MaterializedView, Select, obj("app", "m")},
		{Function, Select, fInt}, {Procedure, Execute, obj("app", "p")},
	} {
		rolledBack(fmt.Sprintf("%d/%d %+v", c.f, c.v, c.tg), fill(script(c.f, c.v, c.tg)))
	}
	for _, v := range []Verb{Select, Insert, Update, Delete} {
		script(ForeignTable, v, obj("app", "ft"))
	}

	// The maintenance statements, each one statement, run as they are.
	for _, c := range []struct {
		f    Family
		v    Verb
		tg   Target
		want string
	}{
		{Table, Vacuum, obj("app", "t"), "VACUUM app.t;\n"},
		{Table, Analyze, obj("app", "t"), "ANALYZE app.t;\n"},
		{Table, Reindex, obj("app", "t"), "REINDEX TABLE app.t;\n"},
		{MaterializedView, Refresh, obj("app", "m"), "REFRESH MATERIALIZED VIEW app.m;\n"},
		{MaterializedView, Vacuum, obj("app", "m"), "VACUUM app.m;\n"},
		{MaterializedView, Analyze, obj("app", "m"), "ANALYZE app.m;\n"},
		{MaterializedView, Reindex, obj("app", "m"), "REINDEX TABLE app.m;\n"},
		{Index, Reindex, part("t_a_idx"), "REINDEX INDEX app.t_a_idx;\n"},
		{Index, Cluster, part("t_a_idx"), "CLUSTER app.t USING t_a_idx;\n"},
		{Index, Reindex, Target{DBName: src, Schema: "app", Name: "m_a_idx", TableName: "m"}, "REINDEX INDEX app.m_a_idx;\n"},
	} {
		text := script(c.f, c.v, c.tg)
		if text != c.want {
			t.Errorf("%d/%d %+v = %q, want %q", c.f, c.v, c.tg, text, c.want)
		}
		if _, err := conn.Exec(ctx, text); err != nil {
			t.Errorf("%s: %v", text, err)
		}
	}

	// What is not there is ErrNotFound, whichever path reads it.
	for _, c := range []struct {
		f  Family
		v  Verb
		tg Target
	}{
		{Table, Create, obj("app", "nope")},
		{Table, Vacuum, obj("app", "nope")},
		{Index, Reindex, Target{DBName: src, Schema: "app", Name: "i", TableName: "nope"}},
		{Function, Select, Target{DBName: src, Schema: "app", Name: "f", Args: []pgmo.OID{16}}},
	} {
		if _, err := Script(ctx, srv, c.f, c.v, c.tg); !errors.Is(err, pgmo.ErrNotFound) {
			t.Errorf("%d/%d %+v: %v, want ErrNotFound", c.f, c.v, c.tg, err)
		}
	}

	// The whole database's objects replay into a second empty database.
	res, err := DatabaseObjects(ctx, srv, src, DatabaseObjectsOptions{IncludePermissions: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Objects == 0 || len(res.Notes) != 0 || len(res.Warnings) != 0 {
		t.Errorf("DatabaseObjects: %d objects, notes %q, warnings %q", res.Objects, res.Notes, res.Warnings)
	}
	if !strings.HasPrefix(res.Text, DatabaseObjectsHeader) {
		t.Errorf("DatabaseObjects text does not start with the header:\n%.300s", res.Text)
	}
	exec(emptyConn, "DROP EVENT TRIGGER et", "DROP SCHEMA app, s2 CASCADE", "DROP EXTENSION citext",
		"DROP SERVER srv, srv2 CASCADE", "DROP FOREIGN DATA WRAPPER w, w2")
	if _, err := emptyConn.Exec(ctx, res.Text); err != nil {
		t.Errorf("DatabaseObjects into the empty database: %v", err)
	}

	// Picked objects are scripted alone, each relation with what follows it
	// (its index, trigger, policy), and closed under what they need, replay too.
	list, err := SelectableObjects(ctx, srv, src)
	if err != nil {
		t.Fatal(err)
	}
	kinds := []pgmo.ScriptedKind{pgmo.ScriptedType, pgmo.ScriptedDomain, pgmo.ScriptedFunction, pgmo.ScriptedProcedure,
		pgmo.ScriptedAggregate, pgmo.ScriptedSequence, pgmo.ScriptedTable, pgmo.ScriptedView}
	picked := slices.DeleteFunc(list, func(o pgmo.ScriptedObject) bool { return !slices.Contains(kinds, o.Kind) })
	sub, err := DatabaseObjects(ctx, srv, src, DatabaseObjectsOptions{Select: Selection(picked)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sub.Text, DatabaseObjectsHeader+selectionHeader) {
		t.Errorf("subset header missing:\n%.400s", sub.Text)
	}
	for _, absent := range []string{"CREATE SCHEMA s2", "CREATE EVENT TRIGGER", "CREATE UNIQUE INDEX", "CREATE MATERIALIZED VIEW",
		"CREATE EXTENSION citext", "CREATE FOREIGN TABLE", "GRANT "} {
		if strings.Contains(sub.Text, absent) {
			t.Errorf("subset holds %s", absent)
		}
	}
	for _, present := range []string{"CREATE SCHEMA app", "CREATE TABLE app.t", "CREATE INDEX t_a_idx", "CREATE TRIGGER t_trg",
		"CREATE POLICY t_pol", "CREATE VIEW app.v", "CREATE SEQUENCE app.seq"} {
		if !strings.Contains(sub.Text, present) {
			t.Errorf("subset lacks %s", present)
		}
	}
	exec(emptyConn, "DROP EVENT TRIGGER et", "DROP SCHEMA app, s2 CASCADE", "DROP EXTENSION citext",
		"DROP SERVER srv, srv2 CASCADE", "DROP FOREIGN DATA WRAPPER w, w2")
	if _, err := emptyConn.Exec(ctx, sub.Text); err != nil {
		t.Errorf("the subset into the empty database: %v", err)
	}
}
