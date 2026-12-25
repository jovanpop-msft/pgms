package maintenance

import (
	"testing"

	"github.com/radix29/pgmo"
)

func TestStatement(t *testing.T) {
	for _, c := range []struct {
		op   Op
		want string
	}{
		{Op{Command: Vacuum}, "VACUUM"},
		{Op{Command: Vacuum, Full: true, Analyze: true}, "VACUUM (FULL, ANALYZE)"},
		{Op{Command: Vacuum, Freeze: true}, "VACUUM (FREEZE)"},
		{Op{Command: Analyze, Full: true}, "ANALYZE"},
		{Op{Command: Reindex, Concurrently: true}, "REINDEX CONCURRENTLY"},
		{Op{Command: Cluster}, "CLUSTER"},
		{Op{Command: Refresh}, "REFRESH MATERIALIZED VIEW"},
		{Op{Command: Refresh, Concurrently: true}, "REFRESH MATERIALIZED VIEW CONCURRENTLY"},
	} {
		if got := c.op.Statement(); got != c.want {
			t.Errorf("%+v.Statement() = %q, want %q", c.op, got, c.want)
		}
	}
}

func TestDoing(t *testing.T) {
	for _, c := range []struct {
		op   Op
		want string
	}{
		{Op{Command: Vacuum, Target: Target{Scope: ScopeRelation, Schema: "app", Relation: "Order"}}, `Vacuuming app."Order"...`},
		{Op{Command: Vacuum, Full: true, Target: Target{Scope: ScopeRelation, Schema: "app", Relation: "t"}}, "Vacuuming (full) app.t..."},
		{Op{Command: Reindex, Target: Target{Scope: ScopeDatabase, DBName: "My DB"}}, `Reindexing database "My DB"...`},
		{Op{Command: Cluster, Target: Target{Scope: ScopeIndex, Schema: "app", Relation: "t", Index: "t_pkey"}}, "Clustering app.t on index t_pkey..."},
	} {
		if got := Doing(c.op); got != c.want {
			t.Errorf("Doing(%+v) = %q, want %q", c.op, got, c.want)
		}
	}
}

func TestDescribe(t *testing.T) {
	const pid = 42
	rel := Target{Scope: ScopeRelation, DBName: "d", Schema: "app", Relation: "t"}
	on := func(schema, name string) pgmo.ProgressTarget {
		return pgmo.ProgressTarget{PID: pid, RelationSchema: schema, RelationName: name}
	}
	other := pgmo.ProgressTarget{PID: 7, RelationSchema: "app", RelationName: "t"}
	for _, c := range []struct {
		name string
		op   Op
		p    *pgmo.Progress
		s    *pgmo.Session
		want string
	}{
		{"no row", Op{Command: Refresh, Target: rel}, &pgmo.Progress{}, nil, "Refreshing app.t..."},
		{"nil progress", Op{Command: Vacuum, Target: rel}, nil, nil, "Vacuuming app.t..."},
		{"another pid's row ignored", Op{Command: Vacuum, Target: rel},
			&pgmo.Progress{Vacuum: []*pgmo.VacuumProgress{{ProgressTarget: other, Phase: "scanning heap", HeapBlocksTotal: 10}}},
			nil, "Vacuuming app.t..."},
		{"heap scan", Op{Command: Vacuum, Target: rel},
			&pgmo.Progress{Vacuum: []*pgmo.VacuumProgress{{ProgressTarget: on("app", "t"), Phase: "scanning heap",
				HeapBlocksScanned: 1234, HeapBlocksTotal: 5678}}},
			nil, "Vacuuming app.t: scanning heap, 1,234 of 5,678 blocks (21%)"},
		{"index phase on 17", Op{Command: Vacuum, Target: rel},
			&pgmo.Progress{Vacuum: []*pgmo.VacuumProgress{{ProgressTarget: on("app", "t"), Phase: "vacuuming indexes",
				IndexesProcessed: 1, IndexesTotal: 3}}},
			nil, "Vacuuming app.t: vacuuming indexes, 1 of 3 indexes"},
		{"index phase before 17", Op{Command: Vacuum, Target: rel},
			&pgmo.Progress{Vacuum: []*pgmo.VacuumProgress{{ProgressTarget: on("app", "t"), Phase: "vacuuming indexes"}}},
			nil, "Vacuuming app.t: vacuuming indexes"},
		{"database-wide names the relation", Op{Command: Analyze, Target: Target{Scope: ScopeDatabase, DBName: "d"}},
			&pgmo.Progress{Analyze: []*pgmo.AnalyzeProgress{{ProgressTarget: on("app", "u"), Phase: "acquiring sample rows",
				SampleBlocksScanned: 30, SampleBlocksTotal: 300}}},
			nil, "Analyzing database d: app.u, acquiring sample rows, 30 of 300 blocks (10%)"},
		{"partition named", Op{Command: Vacuum, Target: rel},
			&pgmo.Progress{Vacuum: []*pgmo.VacuumProgress{{ProgressTarget: on("app", "t_2026"), Phase: "initializing"}}},
			nil, "Vacuuming app.t: app.t_2026, initializing"},
		{"vacuum full", Op{Command: Vacuum, Full: true, Target: rel},
			&pgmo.Progress{Cluster: []*pgmo.ClusterProgress{{ProgressTarget: on("app", "t"), Command: "VACUUM FULL",
				Phase: "writing new heap", HeapTuplesWritten: 12345}}},
			nil, "Vacuuming (full) app.t: writing new heap, 12,345 rows written"},
		{"cluster rebuilding one index", Op{Command: Cluster, Target: Target{Scope: ScopeIndex, Schema: "app", Relation: "t", Index: "t_pkey"}},
			&pgmo.Progress{Cluster: []*pgmo.ClusterProgress{{ProgressTarget: on("app", "t"), Phase: "rebuilding index", IndexRebuildCount: 1}}},
			nil, "Clustering app.t on index t_pkey: rebuilding index, 1 index done"},
		{"reindex table names the index", Op{Command: Reindex, Target: rel},
			&pgmo.Progress{CreateIndex: []*pgmo.CreateIndexProgress{{ProgressTarget: on("app", "t"), IndexName: "t_pkey",
				Phase: "building index: scanning table", BlocksDone: 50, BlocksTotal: 200}}},
			nil, "Reindexing app.t: t_pkey, building index: scanning table, 50 of 200 blocks (25%)"},
		{"reindex index waits for lockers", Op{Command: Reindex, Concurrently: true,
			Target: Target{Scope: ScopeIndex, Schema: "app", Relation: "t", Index: "t_pkey"}},
			&pgmo.Progress{CreateIndex: []*pgmo.CreateIndexProgress{{ProgressTarget: on("app", "t"), IndexName: "t_pkey",
				Phase: "waiting for old snapshots", LockersTotal: 2, LockersDone: 1, CurrentLockerPID: 99}}},
			nil, "Reindexing index app.t_pkey: waiting for old snapshots, 1 of 2 transactions (PID 99)"},
		{"tuples sorted", Op{Command: Reindex, Target: rel},
			&pgmo.Progress{CreateIndex: []*pgmo.CreateIndexProgress{{ProgressTarget: on("app", "t"), IndexName: "t_v",
				Phase: "building index: loading tuples in tree", TuplesDone: 1500, TuplesTotal: 1000}}},
			nil, "Reindexing app.t: t_v, building index: loading tuples in tree, 1,500 of 1,000 rows (100%)"},
		{"lock wait", Op{Command: Vacuum, Full: true, Target: rel}, &pgmo.Progress{},
			&pgmo.Session{WaitEventType: "Lock", BlockedBy: []int{7, 8}},
			"Vacuuming (full) app.t... — waiting for a lock held by PID 7, 8"},
		{"other waits are not shown", Op{Command: Vacuum, Target: rel}, &pgmo.Progress{},
			&pgmo.Session{WaitEventType: "Timeout", WaitEvent: "VacuumDelay"}, "Vacuuming app.t..."},
	} {
		if got := Describe(c.op, c.p, c.s, pid); got != c.want {
			t.Errorf("%s: Describe = %q\nwant %q", c.name, got, c.want)
		}
	}
}

// The Progress tab's rows: COPY and base backups, which no maintenance run
// reports, and the counted share of each phase.
func TestSteps(t *testing.T) {
	for _, tc := range []struct {
		got  Step
		text string
		pct  string
	}{
		{CopyStep(&pgmo.CopyProgress{BytesProcessed: 3 << 20, BytesTotal: 12 << 20, TuplesProcessed: 1500, TuplesSkipped: 2}),
			"3.0 MB of 12 MB (25%), 1,500 rows, 2 skipped", "25%"},
		{CopyStep(&pgmo.CopyProgress{BytesProcessed: 900, TuplesProcessed: 1}), "900 bytes, 1 row", ""},
		{BaseBackupStep(&pgmo.BaseBackupProgress{Phase: "streaming database files", BackupStreamed: 1 << 30,
			BackupTotal: 4 << 30, TablespacesTotal: 2, TablespacesStreamed: 1}),
			"streaming database files, 1.0 GB of 4.0 GB (25%), 1 of 2 tablespaces", "25%"},
		{BaseBackupStep(&pgmo.BaseBackupProgress{Phase: "waiting for checkpoint to finish"}), "waiting for checkpoint to finish", ""},
		{VacuumStep(&pgmo.VacuumProgress{Phase: "scanning heap", HeapBlocksScanned: 50, HeapBlocksTotal: 200}),
			"scanning heap, 50 of 200 blocks (25%)", "25%"},
		{CreateIndexStep(&pgmo.CreateIndexProgress{Phase: "building index", IndexName: "Ix", TuplesDone: 1, TuplesTotal: 4}, true),
			`"Ix", building index, 1 of 4 rows (25%)`, "25%"},
		{ClusterStep(&pgmo.ClusterProgress{Phase: "writing new heap", HeapTuplesWritten: 3}), "writing new heap, 3 rows written", ""},
	} {
		if tc.got.Text != tc.text || tc.got.Percent() != tc.pct {
			t.Errorf("%q %q, want %q %q", tc.got.Text, tc.got.Percent(), tc.text, tc.pct)
		}
	}
	for n, want := range map[int64]string{0: "0 bytes", 1023: "1,023 bytes", 1024: "1.0 kB", 15 << 20: "15 MB", 3 << 40: "3.0 TB"} {
		if got := Size(n); got != want {
			t.Errorf("Size(%d) = %q, want %q", n, got, want)
		}
	}
}
