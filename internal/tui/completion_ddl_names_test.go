package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/tui/sqlparse"
	"github.com/radix29/tuikit/controls/editor"
)

// namesInventory is ddlInventory's database, "x_db", with the names only DDL
// takes: of each kind one the server refuses to drop.
func namesInventory() *completionInventory {
	inv := ddlInventory()
	cat := *inv.catalog
	table := func(schema, name string) pgmo.ObjectName { return pgmo.ObjectName{Schema: schema, Name: name} }
	cat.Sequences = []pgmo.ObjectName{table("app", "x_seq"), table("public", "x_ident"), table("public", "x_seq"), table("sales", "x_off")}
	cat.IdentitySequences = []pgmo.ObjectName{table("public", "x_ident")}
	inv.apply(&cat)
	inv.database = "x_db"
	list := func(names ...completionName) *completionNames {
		n := &completionNames{}
		n.set(names)
		return n
	}
	const dropped, altered, member, owned, stored = sqlparse.DDLDropped, sqlparse.DDLAltered, sqlparse.DDLMember, sqlparse.DDLOwned, sqlparse.DDLStored
	inv.names = completionNameSet{
		sqlparse.DDLIndex: list(
			completionName{name: "x_app", table: table("app", "x_table"), method: "gin"},
			completionName{name: "x_part_i", table: table("public", "x_part"), method: "btree", partitioned: true, refused: sqlparse.DDLClusterOn},
			completionName{name: "x_bloom", table: table("public", "x_table"), method: "bloom",
				refused: sqlparse.DDLClusterBy | sqlparse.DDLClusterOn | sqlparse.DDLIdentity | sqlparse.DDLUnique | sqlparse.DDLPrimaryKey},
			completionName{name: "x_pkey", table: table("public", "x_table"), method: "btree", refused: dropped | sqlparse.DDLUnique | sqlparse.DDLPrimaryKey},
			completionName{name: "X uq", table: table("public", "x_table"), method: "btree", refused: sqlparse.DDLIdentity | sqlparse.DDLPrimaryKey},
			completionName{name: "x_gist", table: table("sales", "x_leads"), method: "gist"},
			completionName{name: "x_sys", table: table("pg_catalog", "x_system"), method: "btree"}),
		sqlparse.DDLTrigger: list(
			completionName{name: "x_tg", table: table("app", "x_table")},
			completionName{name: "x_clone", table: table("public", "x_table"), refused: dropped | altered},
			completionName{name: "X tg", table: table("public", "x_table")},
			completionName{name: "x_tg", table: table("sales", "x_leads")}),
		sqlparse.DDLExtension:   list(completionName{name: "x_ext"}, completionName{name: "x-ext"}),
		sqlparse.DDLIndexMethod: list(completionName{name: "brin"}, completionName{name: "btree"}),
	}
	inv.serverNames = completionNameSet{
		sqlparse.DDLRole: list(completionName{name: "x_boot", refused: dropped | owned}, completionName{name: "x_me", refused: dropped},
			completionName{name: "x_owner", refused: dropped | altered | owned | member}, completionName{name: "x_role"},
			completionName{name: "x_sysrole", refused: dropped | altered | owned}),
		sqlparse.DDLDatabase: list(completionName{name: "x_db"}, completionName{name: "x_other"}, completionName{name: "x_tpl", refused: dropped}),
		sqlparse.DDLTablespace: list(completionName{name: "x_default", refused: dropped}, completionName{name: "x_fast"},
			completionName{name: "x_global", refused: dropped | stored}),
	}
	return inv
}

// Every place of such a name offers those the server takes there, and no other
// kind. An "x" typed gives the labels, words left out.
func TestCompletionDDLNames(t *testing.T) {
	const (
		roles    = "x_boot x_me x_owner x_role x_sysrole"
		alterees = "x_boot x_me x_role"
		members  = "x_boot x_me x_role x_sysrole"
		dbs      = "x_db x_other x_tpl"
		spaces   = "x_default x_fast"
		indexes  = "X_uq x_app x_bloom x_part_i x_pkey sales.x_gist"
		seqs     = "app.x_seq x_ident x_seq sales.x_off"
	)
	for _, tc := range []struct{ text, want string }{
		// Roles.
		{"ALTER TABLE x_table OWNER TO x|", roles},
		{"ALTER TABLE x_table ADD COLUMN c int, OWNER TO x|", roles},
		{"ALTER FUNCTION x_two(integer) OWNER TO x|", roles},
		{"ALTER SERVER s OWNER TO x|", roles},
		{"ALTER DATABASE d OWNER TO x|", roles},
		{"ALTER TABLE x_table OWNER TO x_role |", ""},
		{"ALTER TABLE x_table RENAME owner TO x|", ""},
		{"ALTER TABLE x_table OWNER TO a, x|", ""},
		{"GRANT SELECT ON x_table TO x|", roles},
		{"GRANT SELECT ON TABLE x_table, x_part TO a, x|", roles},
		{"GRANT SELECT ON x_table TO GROUP x|", roles},
		{"GRANT SELECT ON x_table TO a GRANTED BY x|", roles},
		{"REVOKE SELECT ON ALL TABLES IN SCHEMA sales FROM x|", roles},
		{"GRANT x|", members},
		{"GRANT a, x|", members},
		{"GRANT a TO x|", members},
		{"REVOKE ADMIN OPTION FOR x|", roles},
		{"REVOKE a FROM b, x|", roles},
		{"GRANT SELECT (x|", ""},
		{"DROP ROLE x|", "x_role"},
		{"DROP ROLE IF EXISTS a, x|", "x_role"},
		{"DROP USER x|", "x_role"},
		{"DROP USER MAPPING x|", ""},
		{"DROP OWNED BY x|", "x_me x_role"},
		{"REASSIGN OWNED BY a, x|", "x_me x_role"},
		{"REASSIGN OWNED BY a TO x|", roles},
		{"ALTER ROLE x|", alterees},
		{"ALTER USER x|", alterees},
		{"COMMENT ON ROLE x|", roles},
		{"CREATE POLICY p ON x_table TO x|", roles},
		{"CREATE POLICY p ON x_table FOR SELECT TO a, x|", roles},
		{"ALTER POLICY p ON x_table RENAME TO x|", ""},
		{"ALTER DEFAULT PRIVILEGES FOR ROLE x|", roles},
		{"ALTER DEFAULT PRIVILEGES IN SCHEMA sales GRANT SELECT ON TABLES TO x|", roles},
		{"ALTER DEFAULT PRIVILEGES REVOKE SELECT ON TABLES FROM x|", roles},
		{"SET ROLE x|", roles},
		{"SET LOCAL ROLE x|", roles},
		{"SET SESSION ROLE x|", roles},
		{"SET role = x|", roles},
		{"SET ROLE TO x|", roles},
		{"SET ROLE x_role x|", ""},
		{"SET ROLE x_role, x|", ""},
		{"SET SESSION AUTHORIZATION x|", roles},
		{"SET LOCAL SESSION AUTHORIZATION x|", roles},
		{"SET SESSION SESSION AUTHORIZATION x|", roles},
		{"DO $$ BEGIN SET LOCAL ROLE x|; END $$", roles},
		{"CREATE SCHEMA AUTHORIZATION x|", roles},
		{"CREATE SCHEMA IF NOT EXISTS s AUTHORIZATION x|", roles},
		{"CREATE SCHEMA s AUTHORIZATION a CREATE TABLE t (id int REFERENCES x|", "app.x_table sales.x_leads x_part x_table"},
		{"CREATE DATABASE d OWNER x|", roles},
		{"CREATE DATABASE d WITH ENCODING 'UTF8' CONNECTION LIMIT = 5 OWNER = x|", roles},
		{"CREATE DATABASE d OWNER a, x|", ""},
		{"CREATE TABLESPACE t OWNER x|", roles},
		{"CREATE ROLE r IN ROLE x|", members},
		{"CREATE ROLE r LOGIN IN ROLE a, x|", members},
		{"CREATE USER r WITH PASSWORD 'p' IN GROUP x|", members},
		{"CREATE GROUP r ROLE a, b ADMIN c, x|", members},
		{"CREATE ROLE admin IN ROLE a x|", ""},
		{"DROP ROLE public.x|", ""},
		{"DO $$ BEGIN DROP ROLE x|; END $$", "x_role"},
		// Databases and tablespaces.
		{"DROP DATABASE x|", "x_other"},
		{"DROP DATABASE a, x|", ""},
		{"ALTER DATABASE x|", dbs},
		{"GRANT CONNECT ON DATABASE a, x|", dbs},
		{"COMMENT ON DATABASE x|", dbs},
		{"ALTER ROLE r IN DATABASE x|", dbs},
		{"REINDEX DATABASE x|", "x_db"},
		{"REINDEX (VERBOSE) DATABASE CONCURRENTLY x|", "x_db"},
		{"DROP TABLESPACE x|", "x_fast"},
		{"ALTER TABLESPACE x|", spaces + " x_global"},
		{"ALTER TABLE x_table SET TABLESPACE x|", spaces},
		{"ALTER INDEX x_app SET TABLESPACE x|", spaces},
		{"ALTER DATABASE d SET TABLESPACE x|", spaces},
		{"CREATE INDEX ON x_table (id) TABLESPACE x|", spaces},
		{"CREATE TABLE n (a int) TABLESPACE x|", spaces},
		{"GRANT CREATE ON TABLESPACE x|", spaces + " x_global"},
		// Extensions and access methods.
		{"DROP EXTENSION x|", "x_ext x-ext"},
		{"ALTER EXTENSION x|", "x_ext x-ext"},
		{"COMMENT ON EXTENSION x|", "x_ext x-ext"},
		{"CREATE EXTENSION x|", ""},
		{"CREATE INDEX ON x_table USING b|", "brin btree"},
		// Indexes and sequences, in their schemas.
		{"DROP INDEX x|", "X_uq x_app x_bloom x_part_i sales.x_gist"},
		{"DROP INDEX CONCURRENTLY IF EXISTS a, x|", "X_uq x_app x_bloom x_part_i sales.x_gist"},
		{"DROP INDEX public.x|", "X_uq x_bloom x_part_i"},
		{"ALTER INDEX x|", indexes},
		{"ALTER INDEX x_part_i ATTACH PARTITION x|", indexes},
		{"COMMENT ON INDEX x|", indexes},
		{"REINDEX INDEX x|", indexes + " x_sys"},
		{"REINDEX (VERBOSE) TABLE sales.x|", "x_leads"},
		{"DROP SEQUENCE x|", "app.x_seq x_seq sales.x_off"},
		{"ALTER SEQUENCE IF EXISTS x|", seqs},
		{"GRANT USAGE ON SEQUENCE x|", seqs},
		{"DROP SEQUENCE app.x|", "x_seq"},
		// The indexes of a table, by what the statement does with one.
		{"CLUSTER x_table USING x|", "X_uq x_pkey"},
		{"CLUSTER VERBOSE public.x_table USING x|", "X_uq x_pkey"},
		{"CLUSTER (VERBOSE) app.x_table USING x|", "x_app"},
		{"CLUSTER (VERBOSE) x_l|", "sales.x_leads"},
		{"CLUSTER x_part USING x|", "x_part_i"},
		{"CLUSTER nowhere USING x|", ""},
		{"CLUSTER x_table USING public.x|", ""},
		{"CLUSTER x_table USING x_pkey x|", ""},
		{"CLUSTER x_table, x|", ""},
		{"REPACK x_table USING INDEX x|", "X_uq x_pkey"},
		{"REPACK (VERBOSE) x_part USING INDEX x|", "x_part_i"},
		{"REPACK USING INDEX x|", ""},
		{"ALTER TABLE x_table CLUSTER ON x|", "X_uq x_pkey"},
		{"ALTER TABLE x_part CLUSTER ON x|", ""},
		{"ALTER TABLE x_table DROP COLUMN n, CLUSTER ON x|", "X_uq x_pkey"},
		{"ALTER TABLE ONLY x_table REPLICA IDENTITY USING INDEX x|", "x_pkey"},
		{"ALTER TABLE x_table ADD UNIQUE USING INDEX x|", "X_uq"},
		{"ALTER TABLE app.x_table ADD CONSTRAINT c PRIMARY KEY USING INDEX x|", "x_app"},
		{"ALTER TABLE x_table ADD PRIMARY KEY USING INDEX x|", ""},
		{"ALTER TABLE x_table ADD UNIQUE USING INDEX x_uq x|", ""},
		{"ALTER TABLE x_table ADD COLUMN c int UNIQUE USING INDEX x|", ""},
		// Triggers: each with its table, or its table's.
		{"DROP TRIGGER x|", "x_tg_ON_app.x_table X_tg_ON_x_table x_tg_ON_sales.x_leads"},
		{"DROP TRIGGER IF EXISTS x| ON x_table", "X_tg_ON_x_table"},
		{"DROP TRIGGER x| ON nowhere", ""},
		{"ALTER TRIGGER x| ON sales.x_leads RENAME TO y", "x_tg_ON_sales.x_leads"},
		{"COMMENT ON TRIGGER x| ON x_table IS ''", "x_clone_ON_x_table X_tg_ON_x_table"},
		{"ALTER TABLE x_table DISABLE TRIGGER x|", "x_clone X_tg"},
		{"ALTER TABLE x_table ENABLE REPLICA TRIGGER x|", "x_clone X_tg"},
	} {
		items, _ := completeIn(t, namesInventory(), tc.text)
		var got []string
		for _, it := range items {
			if it.Detail != detailKeyword && it.Detail != detailSchema {
				got = append(got, strings.ReplaceAll(it.Label, " ", "_"))
			}
		}
		want := strings.Fields(tc.want)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s\n got %q\nwant %q", tc.text, got, want)
		}
	}
}

// What a commit writes, and the words that stand for a name or follow one.
func TestCompletionDDLNameInserts(t *testing.T) {
	for _, tc := range []struct{ text, label, insert string }{
		{"DROP EXTENSION |", "x-ext", `"x-ext"`},
		{"DROP EXTENSION \"x|\"", "x_ext", `"x_ext"`},
		{"DROP INDEX |", "sales.x_gist", "sales.x_gist"},
		{"DROP TRIGGER |", "X tg ON x_table", `"X tg" ON x_table`},
		{"DROP TRIGGER |", "x_tg ON app.x_table", "x_tg ON app.x_table"},
		{"DROP TRIGGER | ON x_table", "X tg ON x_table", `"X tg"`},
		{"ALTER TABLE x_table DISABLE TRIGGER u|", "USER", "USER"},
		{"ALTER TABLE x_table OWNER TO c|", "CURRENT_USER", "CURRENT_USER"},
		{"GRANT SELECT ON x_table TO p|", "PUBLIC", "PUBLIC"},
		{"SET ROLE n|", "NONE", "NONE"},
		{"SET SESSION AUTHORIZATION d|", "DEFAULT", "DEFAULT"},
		{"CREATE SCHEMA AUTHORIZATION c|", "CURRENT_USER", "CURRENT_USER"},
		{"CREATE DATABASE d OWNER d|", "DEFAULT", "DEFAULT"},
		{"CREATE TABLESPACE t OWNER a l|", "LOCATION", "LOCATION"},
		{"CREATE ROLE r ADMIN c|", "CURRENT_USER", "CURRENT_USER"},
		{"GRANT s|", "SELECT", "SELECT"},
		{"REVOKE g|", "GRANT OPTION FOR", "GRANT OPTION FOR"},
		{"GRANT SELECT o|", "ON", "ON"},
		{"GRANT SELECT ON x_table TO a w|", "WITH GRANT OPTION", "WITH GRANT OPTION"},
		{"GRANT a TO b w|", "WITH ADMIN OPTION", "WITH ADMIN OPTION"},
		{"DROP DATABASE d w|", "WITH (FORCE)", "WITH (FORCE)"},
		{"ALTER SEQUENCE x_seq r|", "RESTART", "RESTART"},
		{"REINDEX i|", "INDEX", "INDEX"},
		{"CLUSTER x_table USING |", "X uq", `"X uq"`},
		{"CLUSTER x_table u|", "USING", "USING"},
		{"REPACK x_table USING i|", "INDEX", "INDEX"},
		{"ALTER TABLE x_table CLUSTER o|", "ON", "ON"},
		{"ALTER TABLE x_table REPLICA i|", "IDENTITY", "IDENTITY"},
		{"ALTER TABLE x_table REPLICA IDENTITY f|", "FULL", "FULL"},
		{"ALTER TABLE x_table REPLICA IDENTITY USING i|", "INDEX", "INDEX"},
		{"ALTER TABLE x_table ADD UNIQUE u|", "USING INDEX", "USING INDEX"},
		{"ALTER TABLE x_table ADD CONSTRAINT c UNIQUE USING INDEX i d|", "DEFERRABLE", "DEFERRABLE"},
	} {
		items, _ := completeIn(t, namesInventory(), tc.text)
		if it, ok := hasLabel(items, tc.label); !ok || it.Text != tc.insert {
			t.Errorf("%s: %q inserts %q, want %q; all %q", tc.text, tc.label, it.Text, tc.insert, itemRows(items))
		}
	}
	for text, label := range map[string]string{
		"ALTER FUNCTION f() OWNER TO p|": "PUBLIC", "GRANT a TO p|": "PUBLIC", "DROP ROLE c|": "CURRENT_USER",
		"SET ROLE c|": "CURRENT_USER", "SET ROLE d|": "DEFAULT", "SET SESSION AUTHORIZATION c|": "CURRENT_USER",
		"CREATE DATABASE d OWNER c|": "CURRENT_USER", "CREATE ROLE r IN ROLE p|": "PUBLIC",
		"DROP ROLE a c|": "CASCADE", "DROP TABLESPACE a c|": "CASCADE",
	} {
		items, _ := completeIn(t, namesInventory(), text)
		if _, ok := hasLabel(items, label); ok {
			t.Errorf("%s offers %s, which the server refuses", text, label)
		}
	}
	inv := namesInventory()
	for version, want := range map[pgmo.ServerVersion]bool{pgmo.PostgreSQL16: false, pgmo.PostgreSQL17: true} {
		inv.version = version
		items, _ := completeIn(t, inv, "GRANT m|")
		if _, ok := hasLabel(items, "MAINTAIN"); ok != want {
			t.Errorf("%v: MAINTAIN offered = %v", version, ok)
		}
	}
}

// A list is waited for on its own, and a failed read leaves the words.
func TestCompletionDDLNamesLoading(t *testing.T) {
	placeholder := func(it editor.CompletionItem) bool { return it.Placeholder }
	inv := namesInventory()
	inv.serverNames[sqlparse.DDLRole] = &completionNames{loading: true}
	inv.names[sqlparse.DDLIndex] = &completionNames{loading: true}
	for text, want := range map[string]bool{"DROP ROLE |": true, "DROP INDEX |": true, "ALTER INDEX x_app SET (|": true, "DROP DATABASE |": false,
		"DROP SEQUENCE |": false} {
		if items, _ := completeIn(t, inv, text); slices.ContainsFunc(items, placeholder) != want {
			t.Errorf("%s = %q", text, itemRows(items))
		}
	}
	noCatalog := &completionInventory{loading: true, names: inv.names, serverNames: namesInventory().serverNames}
	if items, _ := completeIn(t, noCatalog, "DROP ROLE |"); !slices.Equal(itemRows(items), []string{"x_role|role"}) {
		t.Errorf("without a catalog = %q", itemRows(items))
	}
	inv.serverNames[sqlparse.DDLRole] = &completionNames{err: errors.New("refused")}
	if items, _ := completeIn(t, inv, "ALTER TABLE x_table OWNER TO cu|"); !slices.Equal(slicex.Map(items,
		func(it editor.CompletionItem) string { return it.Label }), []string{"CURRENT_USER", "CURRENT_ROLE"}) {
		t.Errorf("after a failed read = %q", itemRows(items))
	}
}

// The cluster's lists are one server identity's, a database's its inventory's; a
// disconnect of the connection they were read through drops them and their load.
func TestCompletionNamesPurge(t *testing.T) {
	a := newTestApp()
	reader := &db.ServerConn{Opts: config.Connection{Host: "one"}}
	other := &db.ServerConn{Opts: config.Connection{Host: "two"}}
	set := a.completionServerNamesFor(reader)
	if len(a.completionServerNamesFor(other)) != 0 || a.completionServerNames[connectionIdentity(reader)] == nil {
		t.Fatal("the lists are not the server's")
	}
	set[sqlparse.DDLTablespace] = &completionNames{}
	a.reloadNames(set, reader, "d")
	if set[sqlparse.DDLTablespace].loading {
		t.Fatal("a refresh read names nobody asked for")
	}
	roles, indexes := &completionNames{sc: reader}, &completionNames{sc: reader}
	set[sqlparse.DDLRole] = roles
	a.completion = map[string]*completionInventory{completionKey(reader, "d"): {sc: reader, names: completionNameSet{sqlparse.DDLIndex: indexes}}}
	rolesCtx, _ := roles.load.Begin(context.Background())
	indexesCtx, _ := indexes.load.Begin(context.Background())
	a.purgeCompletion(other)
	if rolesCtx.Err() != nil || indexesCtx.Err() != nil || set[sqlparse.DDLRole] != roles {
		t.Fatal("another server's disconnect dropped the lists")
	}
	a.purgeCompletion(reader)
	if rolesCtx.Err() == nil || indexesCtx.Err() == nil || set[sqlparse.DDLRole] != nil {
		t.Fatal("the disconnect kept the lists or their load")
	}
}
