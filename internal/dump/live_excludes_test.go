//go:build livedb

package dump

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/radix29/pgmo"
)

// pg_dump's own matching of the exclude patterns, on a throwaway database:
// folding, quoting, wildcards, a partitioned table, and a table out of the
// search path, which an unqualified pattern does not reach.
func TestLiveUnmatchedExcludes(t *testing.T) {
	if *livedb == "" {
		t.Skip("-livedb not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	co := pgmo.ConnectionOptions{ConnString: *livedb}
	srv, err := pgmo.Connect(ctx, co)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close) // after the drop below
	c, err := Find(ctx, PgDump, "")
	if err != nil {
		t.Skip(err)
	}
	name := "pgms_test_excl_" + strconv.FormatInt(time.Now().UnixNano()%1e9, 36)
	if _, err := srv.CreateDatabase(ctx, pgmo.CreateDatabaseRequest{Name: name, Template: "template0"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		srv.ReleaseDatabase(ctx, name)
		if err := srv.DatabaseRef(name).Drop(ctx, pgmo.DropDatabaseOptions{Force: true}); err != nil {
			t.Error(err)
		}
	})
	if _, err := srv.DatabaseQuerier(name).Exec(ctx, `CREATE TABLE log_a (id int);
		CREATE TABLE "Big" (id int);
		CREATE TABLE part (id int) PARTITION BY RANGE (id);
		CREATE SCHEMA audit; CREATE TABLE audit.trail (id int);`); err != nil {
		t.Fatal(err)
	}
	got, err := c.UnmatchedExcludes(ctx, co, name, DumpOptions{
		ExcludeSchemas:   []string{"AUDIT", "adit"},
		ExcludeTables:    []string{"LOG_*", `"Big"`, "Big", "part", "audit.trail", "trail"},
		ExcludeTableData: []string{"log_?", "lgo_*"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"No schema matches the exclude pattern adit.", "No table matches the exclude pattern Big.",
		"No table matches the exclude pattern trail.", "No table matches the exclude pattern lgo_*."}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

// A pattern past ASCII matches in a database of another encoding, for the
// check and for the dump.
func TestLivePatternsInLatin1(t *testing.T) {
	if *livedb == "" {
		t.Skip("-livedb not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	co := pgmo.ConnectionOptions{ConnString: *livedb}
	srv, err := pgmo.Connect(ctx, co)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close) // after the drop below
	c, err := Find(ctx, PgDump, "")
	if err != nil {
		t.Skip(err)
	}
	name := "pgms_test_latin_" + strconv.FormatInt(time.Now().UnixNano()%1e9, 36)
	if _, err := srv.CreateDatabase(ctx, pgmo.CreateDatabaseRequest{Name: name, Template: "template0",
		Encoding: "LATIN1", Collate: "C", CType: "C"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		srv.ReleaseDatabase(ctx, name)
		if err := srv.DatabaseRef(name).Drop(ctx, pgmo.DropDatabaseOptions{Force: true}); err != nil {
			t.Error(err)
		}
	})
	if _, err := srv.DatabaseQuerier(name).Exec(ctx, `CREATE TABLE "tablé" (id int); CREATE TABLE "autré" (id int)`); err != nil {
		t.Fatal(err)
	}
	o := DumpOptions{Format: FormatPlain, Path: filepath.Join(t.TempDir(), "d.sql"), Encoding: "LATIN1", ExcludeTables: []string{"tablé"}}
	if got, err := c.UnmatchedExcludes(ctx, co, name, o); err != nil || len(got) != 0 {
		t.Errorf("unmatched %q, %v", got, err)
	}
	if _, err := c.Dump(ctx, co, srv.Version(), name, o); err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(o.Path)
	if err != nil || strings.Contains(string(text), "tablé") || !strings.Contains(string(text), "autré") {
		t.Errorf("the dump holds the excluded table or lacks the other (%v):\n%s", err, text)
	}
}
