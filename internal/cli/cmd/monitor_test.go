package cmd

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
)

// Over several reads a wait's sessions are its average, since the first
// read's server time and elapsed to the last; the hidden count is the most
// one read had.
func TestWaitTallyAverages(t *testing.T) {
	t0 := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	read := func(at time.Time, ss ...*pgmo.Session) []*pgmo.Session {
		for _, s := range ss {
			s.SampledAt = at
		}
		return ss
	}
	lock := func() *pgmo.Session {
		return &pgmo.Session{State: "active", WaitEventType: "Lock", WaitEvent: "relation"}
	}
	var w waitTally
	w.add(read(t0, lock(), lock(), &pgmo.Session{State: "active"}), false)
	w.add(read(t0.Add(time.Second), lock(), &pgmo.Session{DetailsHidden: true}, &pgmo.Session{DetailsHidden: true}), false)
	w.add(read(t0.Add(2*time.Second), &pgmo.Session{State: "active", WaitEventType: "IO", WaitEvent: "DataFileRead"}), false)

	if w.samples != 3 || !w.first.Equal(t0) || w.last.Sub(w.first) != 2*time.Second || w.hidden != 2 {
		t.Errorf("tally %d samples, %v to %v, hidden %d", w.samples, w.first, w.last, w.hidden)
	}
	events, cats, total := w.rows()
	got := slicex.Map(events, func(e waitRow) string { return fmt.Sprintf("%s %.4f", e.event.Label(), e.sessions) })
	if want := []string{"Lock: relation 1.0000", "CPU 0.3333", "IO: DataFileRead 0.3333"}; !slices.Equal(got, want) {
		t.Errorf("events %v, want %v", got, want)
	}
	if fmt.Sprintf("%.4f", total) != "1.6667" || cats[0].name != "Lock" || len(cats) != 9 {
		t.Errorf("total %v, categories %v", total, cats)
	}
	if c := *shareCell(1, total); c != "60.00" {
		t.Errorf("Lock's share %s", c)
	}
	if shareCell(0, 0) != nil {
		t.Error("a share of nothing is not NULL")
	}
}

func TestTopQueriesSetRow(t *testing.T) {
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	set := topQueriesSet([]*pgmo.StatementStats{{
		Database: "shop", Role: "app", TopLevel: true, QueryID: -7, Calls: 4,
		TotalExecTime: 1500 * time.Microsecond, TotalPlanTime: 500 * time.Microsecond,
		MeanExecTime: 375 * time.Microsecond, Plans: 4, Rows: 8, SharedBlocksHit: 10, WALBytes: 120,
		StatsSince: since, Query: "select $1",
	}, {Role: "other", DetailsHidden: true, Calls: 1}})
	if len(set.Columns) != len(set.Rows[0]) {
		t.Fatalf("%d columns, %d cells", len(set.Columns), len(set.Rows[0]))
	}
	cell := func(row int, name string) string {
		for i, c := range set.Columns {
			if c.Name == name {
				if v := set.Rows[row][i]; v != nil {
					return *v
				}
				return "NULL"
			}
		}
		t.Fatalf("no column %s", name)
		return ""
	}
	for name, want := range map[string]string{
		"n": "1", "database": "shop", "query_id": "-7", "total_ms": "2.000", "mean_ms": "0.375",
		"plan_ms": "0.500", "wal_bytes": "120", "stats_since": "2026-12-01 00:00:00.000Z", "query": "select $1",
	} {
		if got := cell(0, name); got != want {
			t.Errorf("%s = %s, want %s", name, got, want)
		}
	}
	for name, want := range map[string]string{"n": "2", "database": "NULL", "query_id": "NULL", "query": "NULL"} {
		if got := cell(1, name); got != want {
			t.Errorf("hidden %s = %s, want %s", name, got, want)
		}
	}
}
