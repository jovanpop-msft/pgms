package tui

import (
	"context"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/propsheet"
)

func TestPctText(t *testing.T) {
	if got := pctText(math.NaN()); got != "—" {
		t.Errorf("NaN = %q, want —", got)
	}
	if got := pctText(30.149); got != "30.1 %" {
		t.Errorf("30.149 = %q, want 30.1 %%", got)
	}
}

// TestIndexStatsRowsUnmeasured: an index pgstatindex cannot measure is a
// note, not a failed page, and is not sent to the server (r has no
// connection; a read would panic).
func TestIndexStatsRowsUnmeasured(t *testing.T) {
	for _, tc := range []struct {
		name        string
		i           pgmo.Index
		partitioned bool
		want        string
	}{
		{"hash", pgmo.Index{Name: "h", Method: "hash"}, false, "B-tree indexes only; this one is hash"},
		{"partitioned", pgmo.Index{Name: "p", Method: "btree"}, true, "partitioned index holds no data"},
	} {
		rows, err := indexStatsRows(context.Background(), indexRelation{}, &tc.i, tc.partitioned)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(rows) != 1 {
			t.Fatalf("%s: %d rows, want one note", tc.name, len(rows))
		}
		n, ok := rows[0].(*propsheet.NoteRow)
		if !ok || !strings.Contains(n.Text(), tc.want) {
			t.Errorf("%s: row %#v, want a note with %q", tc.name, rows[0], tc.want)
		}
	}
}

// The Fragmentation page offers its actions by the relation's ACL as well as
// its owner, as the tree's Maintenance cascade does: a role granted MAINTAIN
// (17 and later) keeps Reindex. An exclusion constraint's index has no Reindex
// Concurrently, which the server refuses whoever asks.
func TestIndexFragmentationActions(t *testing.T) {
	f := pgmotest.New(t)
	f.Version = pgmo.PostgreSQL18
	f.On("pg_control_system", pgmotest.Rows([]any{int64(77)}))
	f.On("pg_has_role", pgmotest.Rows([]any{"app", false, true, false, false, false, []string{}, []string{},
		[]string{"app", "other", "own"}, []bool{true, false, false}, []bool{false, false, false}, []bool{false, false, false}}))
	table := tableRow("app", "t", "", false)
	table[19], table[20], table[21], table[22] = []string{"app"}, []string{"own"}, []string{"MAINTAIN"}, []bool{false}
	f.On("FROM pg_catalog.pg_class c\nJOIN", rowsOf(tableTypes, table))
	index := func(oid uint32, name, method string, exclusion bool) []any {
		return []any{oid, name, "CREATE INDEX", method, false, false, exclusion, false, false, true,
			[]string{"a"}, []string{}, "", "", "", nil, "", "", "", nil, nil, false, "", ""}
	}
	f.On("FROM pg_catalog.pg_index i", rowsOf([]uint32{pgtype.OIDOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextOID,
		pgtype.BoolOID, pgtype.BoolOID, pgtype.BoolOID, pgtype.BoolOID, pgtype.BoolOID, pgtype.BoolOID,
		pgtype.TextArrayOID, pgtype.TextArrayOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextOID, pgtype.TextArrayOID,
		pgtype.TextOID, pgtype.TextOID, pgtype.TextOID, pgtype.Int4ArrayOID, pgtype.Int4ArrayOID, pgtype.BoolOID,
		pgtype.TextOID, pgtype.TextOID}, index(1, "ex", "gist", true), index(2, "h", "hash", false)))
	database := databaseRow(pgmotest.DefaultDatabase, false, true, -1)
	database[2] = "other"
	f.On("FROM pg_catalog.pg_database d", rowsOf(databaseTypes, database))
	schema := schemaRow("app")
	f.On("FROM pg_catalog.pg_namespace n", func(q pgmotest.Query) pgmotest.Result { return rowsOf(schemaTypes, schema)(q) })
	sc := &db.ServerConn{Server: f.Server()}
	sc.ProbeCapabilities(t.Context())

	a := newTestApp()
	r := indexRelation{sc: sc, dbName: pgmotest.DefaultDatabase, schema: "app", rel: "t"}
	for _, tc := range []struct {
		name  string
		usage bool
		want  []string
	}{
		{"ex", true, []string{"Reindex", "Analyze"}},
		{"h", true, []string{"Reindex", "Reindex Concurrently", "Analyze"}},
		{"h", false, nil}, // MAINTAIN without USAGE on the schema
	} {
		name, want := tc.name, tc.want
		schema = schemaRow("app")
		if tc.usage {
			schema[6], schema[7], schema[8], schema[9] = []string{"app"}, []string{"own"}, []string{"USAGE"}, []bool{false}
		}
		form, _, err := pageIndexFragmentation(a.propDialog(), r, name).load(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, row := range form.Rows() {
			if b, ok := row.(*propsheet.ButtonsRow); ok {
				for _, btn := range b.Buttons() {
					got = append(got, btn.Label())
				}
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: actions %v, want %v", name, got, want)
		}
		if noted := formHasNote(form, "Requires USAGE on the schema"); noted == tc.usage {
			t.Errorf("%s: USAGE held %v, the note asking for it shown %v", name, tc.usage, noted)
		}
	}
}

// TestDefinitionRowReadsAsSQL: the read-only definition of an index, a view or
// a routine takes a$1 whole and marks a zero-width space, and keeps the stored
// text's tabs, which sqledit.Configure would expand.
func TestDefinitionRowReadsAsSQL(t *testing.T) {
	const text = "\u200b a$1\tb"
	ed := definitionRow("Statement", text, 6).Editor()
	if got := ed.Text(); got != text {
		t.Errorf("text = %q, want %q", got, text)
	}
	ed.SelectRange(0, 3, 0, 3)
	if got := ed.WordAtCursor(); got != "a$1" {
		t.Errorf("WordAtCursor = %q, want a$1", got)
	}
	ed.SelectRange(0, 1, 0, 1)
	if got := ed.CursorColumn(); got != 1 {
		t.Errorf("a zero-width space takes %d columns, want 1", got)
	}
}
