package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/radix29/gokit/slicex"
)

func historyPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), backupHistoryFileName)
}

func rec(server, db, path string, at time.Time) BackupRecord {
	return BackupRecord{Server: server, Database: db, Kind: BackupKindDatabase, Format: "custom",
		Path: path, Bytes: 42, Started: at, Finished: at.Add(time.Second), Client: "pg_dump 18.7"}
}

func recordSaved(t *testing.T, h *BackupHistory, r BackupRecord) {
	t.Helper()
	if err := h.Record(r); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if err := h.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
}

// The history must survive a restart: the second read is fresh from disk,
// newest first, filtered by cluster, kind and database.
func TestBackupHistoryRoundTripThroughTheFile(t *testing.T) {
	path := historyPath(t)
	h := LoadBackupHistoryFrom(path)
	t0 := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	recordSaved(t, h, rec("db1:5432", "sales", "/b/sales_1.dump", t0))
	recordSaved(t, h, rec("db1:5432", "hr", "/b/hr_1.dump", t0.Add(time.Minute)))
	recordSaved(t, h, rec("db2:5432", "sales", "/c/sales_2.dump", t0.Add(2*time.Minute)))
	g := BackupRecord{Server: "db1:5432", Kind: BackupKindGlobals, Format: "plain", Path: "/g/globals.sql",
		Finished: t0.Add(3 * time.Minute)}
	recordSaved(t, h, g)

	back := LoadBackupHistoryFrom(path)
	all := back.All()
	if len(all) != 4 || all[0].Path != "/g/globals.sql" || all[3].Path != "/b/sales_1.dump" {
		t.Fatalf("All after reload = %+v, want the four, newest first", all)
	}
	if !all[3].Finished.Equal(t0.Add(time.Second)) || all[3].Bytes != 42 || all[3].Client != "pg_dump 18.7" {
		t.Errorf("a record lost fields on the round trip: %+v", all[3])
	}
	if got := back.For(Cluster{Key: "db1:5432"}, BackupKindDatabase, "sales"); len(got) != 1 || got[0].Path != "/b/sales_1.dump" {
		t.Errorf("For(db1, sales) = %+v, want db1's one dump of sales", got)
	}
	if got := back.For(Cluster{Key: "db1:5432"}, BackupKindGlobals, ""); len(got) != 1 || got[0].Path != "/g/globals.sql" {
		t.Errorf("For(db1, globals) = %+v, want the globals script", got)
	}
	if got := back.LastDir(BackupKindDatabase); got != filepath.FromSlash("/c") {
		t.Errorf("LastDir(database) = %q, want the newest dump's folder /c", got)
	}
	if got := back.LastDir(BackupKindGlobals); got != filepath.FromSlash("/g") {
		t.Errorf("LastDir(globals) = %q, want /g", got)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("the file's mode is %v, want 0600", fi.Mode().Perm())
		}
	}
}

// Two instances each save their own records: neither loses the other's.
func TestBackupHistoryKeepsAnotherInstancesRecords(t *testing.T) {
	path := historyPath(t)
	a, b := LoadBackupHistoryFrom(path), LoadBackupHistoryFrom(path)
	t0 := time.Now()
	recordSaved(t, a, rec("s:5432", "x", "/a.dump", t0))
	recordSaved(t, b, rec("s:5432", "y", "/b.dump", t0.Add(time.Second)))
	if got := LoadBackupHistoryFrom(path).All(); len(got) != 2 {
		t.Fatalf("the file holds %d records, want both instances' 2", len(got))
	}
	if got := b.All(); len(got) != 2 {
		t.Errorf("the second instance sees %d records after its save, want 2 (it adopts the file)", len(got))
	}
}

// The oldest records go once the cap is reached, in memory and on disk.
func TestBackupHistoryIsCapped(t *testing.T) {
	path := historyPath(t)
	h := LoadBackupHistoryFrom(path)
	t0 := time.Now()
	for i := range MaxBackupHistory + 5 {
		if err := h.Record(rec("s:5432", "x", "/d/"+time.Duration(i).String(), t0)); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.Save(); err != nil {
		t.Fatal(err)
	}
	for _, got := range [][]BackupRecord{h.All(), LoadBackupHistoryFrom(path).All()} {
		if len(got) != MaxBackupHistory {
			t.Fatalf("%d records kept, want %d", len(got), MaxBackupHistory)
		}
		if got[len(got)-1].Path != "/d/5ns" {
			t.Errorf("the oldest kept is %q, want /d/5ns (the first five dropped)", got[len(got)-1].Path)
		}
	}
}

// A file that does not parse is kept aside and the history starts empty;
// one that cannot be kept aside write-protects the history.
func TestBackupHistoryCorruptFile(t *testing.T) {
	path := historyPath(t)
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := LoadBackupHistoryFrom(path)
	if len(h.All()) != 0 {
		t.Errorf("a corrupt file loaded %d records, want none", len(h.All()))
	}
	recordSaved(t, h, rec("s:5432", "x", "/a.dump", time.Now()))
	matches, _ := filepath.Glob(path + "*")
	if len(matches) < 2 {
		t.Errorf("the corrupt bytes were not kept aside: %v", matches)
	}

	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	failKeepCorrupt(t)
	h = LoadBackupHistoryFrom(path)
	h.Record(rec("s:5432", "x", "/b.dump", time.Now()))
	if err := h.Save(); err == nil || !strings.Contains(err.Error(), "not saving over") {
		t.Errorf("Save over an unreadable file = %v, want a refusal", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "{not json" {
		t.Errorf("the only copy was overwritten: %q", data)
	}
}

// A wrongly typed value loses its record only; one missing what names it is
// dropped.
func TestBackupHistoryWronglyTypedValue(t *testing.T) {
	path := historyPath(t)
	data := `{"backups": [
  {"server": "s:5432", "database": "x", "kind": "database", "format": "custom", "path": "/a.dump", "bytes": 1},
  {"server": "s:5432", "database": "y", "kind": "database", "format": "custom", "path": "/b.dump", "bytes": "big"}
]}`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	got := LoadBackupHistoryFrom(path).All()
	if len(got) == 0 || got[len(got)-1].Path != "/a.dump" {
		t.Errorf("records = %+v, want /a.dump kept", got)
	}
}

func TestBackupRecordRestorable(t *testing.T) {
	for _, tc := range []struct {
		r    BackupRecord
		want bool
	}{
		{BackupRecord{Kind: BackupKindDatabase, Format: "custom"}, true},
		{BackupRecord{Kind: BackupKindDatabase, Format: "directory"}, true},
		{BackupRecord{Kind: BackupKindDatabase, Format: "plain"}, false},
		{BackupRecord{Kind: BackupKindGlobals, Format: "plain"}, false},
	} {
		if got := tc.r.Restorable(); got != tc.want {
			t.Errorf("%+v.Restorable() = %v, want %v", tc.r, got, tc.want)
		}
	}
}

// One server's backups are found by any address that reaches it, and a record
// or a server without an identifier by its address alone.
func TestBackupHistoryJoinsAServersAddresses(t *testing.T) {
	path := historyPath(t)
	h := LoadBackupHistoryFrom(path)
	t0 := time.Now()
	byName, byIP := rec("db1:5432", "x", "/name", t0), rec("10.0.0.1:5432", "x", "/ip", t0)
	byName.SystemID, byIP.SystemID, byIP.ServerLabel = "77", "77", "10.0.0.1"
	other := rec("db2:5432", "x", "/other", t0)
	other.SystemID = "88"
	for _, r := range []BackupRecord{byName, byIP, other, rec("db1:5432", "x", "/old", t0), rec("db3:5432", "x", "/old3", t0)} {
		recordSaved(t, h, r)
	}
	h = LoadBackupHistoryFrom(path)
	for _, tc := range []struct {
		c    Cluster
		want string
	}{
		{Cluster{"db1:5432", "77"}, "/old /ip /name"},
		{Cluster{"10.0.0.1:5432", "77"}, "/ip /name"},
		{Cluster{"db1:5432", "99"}, "/old /name"}, // after pg_upgrade
		{Cluster{"db1:5432", ""}, "/old /name"},
		{Cluster{"db3:5432", ""}, "/old3"},
		{Cluster{"new:5432", ""}, ""}, // an unknown identifier matches no other
	} {
		got := slicex.Map(h.For(tc.c, BackupKindDatabase, "x"), func(r BackupRecord) string { return r.Path })
		if strings.Join(got, " ") != tc.want {
			t.Errorf("For(%+v) = %v, want %s", tc.c, got, tc.want)
		}
	}
	c := Cluster{"db1:5432", "77"}
	if a, b, n := byName.Origin(c), byIP.Origin(c), other.Origin(c); a != "" || b != "10.0.0.1" || n != "db2:5432" {
		t.Errorf("origins %q, %q, %q", a, b, n)
	}
}
