package activity

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
)

// pair collects two reads of counterSource ten server seconds apart, every
// counter having grown by its base value.
func pair(t *testing.T, v pgmo.ServerVersion) (prev, cur *Snapshot) {
	t.Helper()
	var err error
	if prev, err = Collect(context.Background(), counterSource(v, 0)); err != nil {
		t.Fatal(err)
	}
	if cur, err = Collect(context.Background(), counterSource(v, 1)); err != nil {
		t.Fatal(err)
	}
	return prev, cur
}

// near compares floats computed by different routes.
func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

type check struct {
	name      string
	got, want float64
}

func checkAll(t *testing.T, checks []check) {
	t.Helper()
	for _, c := range checks {
		if !near(c.got, c.want) {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
}

// The first tick has nothing to difference: gauges only, every rate zero.
func TestDeriveWithNoPreviousSnapshot(t *testing.T) {
	_, cur := pair(t, pgmo.PostgreSQL18)
	s := Derive(nil, cur)
	if s.Interval != 0 {
		t.Errorf("Interval = %v, want 0", s.Interval)
	}
	if s.Databases.CommitsSec != 0 || s.IO.ReadMBSec != 0 || s.WAL.RecordsSec != 0 || s.Checkpoints.TimedSec != 0 {
		t.Errorf("a rate without a previous read: %+v", s)
	}
	if s.Sessions.Active != 4 || s.Databases.Backends != 5 || s.Load() != 4 {
		t.Errorf("gauges lost on the first tick: sessions %+v, backends %v, load %v", s.Sessions, s.Databases.Backends, s.Load())
	}
	if s.Databases.CacheHitPct != 100 {
		t.Errorf("CacheHitPct with no lookups = %v, want 100", s.Databases.CacheHitPct)
	}
	if s.Detail == nil {
		t.Error("the first sample has no Detail")
	}
}

// Every database's counters summed, over the server's ten seconds.
func TestDeriveDatabaseRates(t *testing.T) {
	prev, cur := pair(t, pgmo.PostgreSQL18)
	s := Derive(prev, cur)
	d := s.Databases
	checkAll(t, []check{
		{"CommitsSec", d.CommitsSec, 110},
		{"RollbacksSec", d.RollbacksSec, 1},
		{"TransactionsSec", d.TransactionsSec(), 111},
		{"BlocksReadSec", d.BlocksReadSec, 11},
		{"BlocksHitSec", d.BlocksHitSec, 99},
		{"CacheHitPct", d.CacheHitPct, 90},
		{"TuplesReturnedSec", d.TuplesReturnedSec, 500},
		{"TuplesFetchedSec", d.TuplesFetchedSec, 400},
		{"TuplesInsertedSec", d.TuplesInsertedSec, 30},
		{"TuplesUpdatedSec", d.TuplesUpdatedSec, 20},
		{"TuplesDeletedSec", d.TuplesDeletedSec, 10},
		{"TempFilesSec", d.TempFilesSec, 0.2},
		{"TempMBSec", d.TempMBSec, 2},
		{"DeadlocksSec", d.DeadlocksSec, 0.1},
		{"SessionsSec", d.SessionsSec, 5},
		{"Backends", d.Backends, 5},
	})
	if d.Database != "Total" {
		t.Errorf("total's Database = %q", d.Database)
	}
	if s.Interval != cur.At.Sub(prev.At) {
		t.Errorf("Interval = %v, want the client's time between the reads", s.Interval)
	}

	names := slicex.Map(s.Detail.PerDatabase, func(p DatabaseActivity) string { return p.Database })
	if len(names) != 3 || names[0] != "app" || names[1] != "postgres" || names[2] != SharedCatalogs {
		t.Errorf("PerDatabase order = %q, want app, postgres, then the shared catalogs", names)
	}
	if app := s.Detail.PerDatabase[0]; !near(app.CacheHitPct, 90) || !near(app.TransactionsSec(), 101) {
		t.Errorf("app = %+v", app)
	}
}

// A reset between reads (counters back to zero and refilled, or merely
// lower) must read as no activity, not as a spike or a negative rate.
func TestDeriveIgnoresResetCounters(t *testing.T) {
	prev, cur := pair(t, pgmo.PostgreSQL18)
	// app reset in between, and refilled past its old value.
	cur.Databases[1].StatsReset = t0.Add(5 * time.Second)
	cur.Databases[1].XactCommit = 5000
	// postgres went backwards without a visible reset (a crash).
	cur.Databases[2].XactCommit = 0
	cur.WAL.StatsReset = t0.Add(5 * time.Second)

	s := Derive(prev, cur)
	if s.Databases.CommitsSec != 0 {
		t.Errorf("CommitsSec across resets = %v, want 0", s.Databases.CommitsSec)
	}
	if s.Databases.Backends != 5 {
		t.Errorf("a reset lost the Backends gauge: %v", s.Databases.Backends)
	}
	if s.WAL.RecordsSec != 0 {
		t.Errorf("WAL RecordsSec across a reset = %v, want 0", s.WAL.RecordsSec)
	}
}

// A database created between reads has no rate yet; one dropped is gone.
func TestDeriveSkipsUnpairedDatabases(t *testing.T) {
	prev, cur := pair(t, pgmo.PostgreSQL18)
	cur.Databases = append(cur.Databases, &pgmo.DatabaseStats{DatabaseOID: 9, Database: "new", XactCommit: 1e6, Backends: 1, SampledAt: cur.Databases[0].SampledAt})
	s := Derive(prev, cur)
	if !near(s.Databases.CommitsSec, 110) {
		t.Errorf("CommitsSec = %v: a new database's lifetime total counted as one interval's", s.Databases.CommitsSec)
	}
	if len(s.Detail.PerDatabase) != 4 {
		t.Errorf("the new database is not listed: %+v", s.Detail.PerDatabase)
	}
}

// pg_stat_io (16+): every object but WAL in the data total, the latency
// weighted by operations, WAL's rows (18) as WAL writes.
func TestDeriveIOFromPgStatIO(t *testing.T) {
	for _, v := range []pgmo.ServerVersion{pgmo.PostgreSQL16, pgmo.PostgreSQL17, pgmo.PostgreSQL18} {
		t.Run(v.String(), func(t *testing.T) {
			prev, cur := pair(t, v)
			s := Derive(prev, cur)
			if s.IOFromBlocks {
				t.Error("IOFromBlocks set with pg_stat_io read")
			}
			io := s.IO
			mb := 8192.0 / bytesPerMB
			checkAll(t, []check{
				{"ReadMBSec", io.ReadMBSec, 110 * mb / 10},
				{"WriteMBSec", io.WriteMBSec, 100 * mb / 10},
				{"ExtendMBSec", io.ExtendMBSec, 5 * mb / 10},
				{"HitsSec", io.HitsSec, 90},
				{"EvictionsSec", io.EvictionsSec, 0.7},
				{"FsyncsSec", io.FsyncsSec, 0.4},
				{"MsPerRead", io.MsPerRead, 200.0 / 110},
				{"MsPerWrite", io.MsPerWrite, 0.6},
				// Client backends' shared-buffer writes: not the temp
				// relation's, not the checkpointer's.
				{"BuffersBackendSec", s.Checkpoints.BuffersBackendSec, 2},
			})
			wantWrites, wantSyncs := 4.0, 2.0 // pg_stat_wal before 18
			if v >= pgmo.PostgreSQL18 {
				wantWrites, wantSyncs = 6, 3 // pg_stat_io's WAL rows
			}
			checkAll(t, []check{
				{"WAL.WritesSec", s.WAL.WritesSec, wantWrites},
				{"WAL.SyncsSec", s.WAL.SyncsSec, wantSyncs},
			})
			byProc := s.Detail.IOByProcess
			if len(byProc) == 0 || byProc[0].BackendType != "checkpointer" {
				t.Errorf("IOByProcess = %+v, want process-kind order", byProc)
			}
			for _, a := range byProc {
				if a.Label() == "client backend (temp relation)" {
					return
				}
			}
			t.Errorf("no temp relation row labelled in %+v", byProc)
		})
	}
}

// PostgreSQL 15: blocks from pg_stat_database and pg_stat_bgwriter.
func TestDeriveIOFromBlocksOn15(t *testing.T) {
	prev, cur := pair(t, pgmo.PostgreSQL15)
	s := Derive(prev, cur)
	if !s.IOFromBlocks {
		t.Error("IOFromBlocks not set on 15")
	}
	mb := 8192.0 / bytesPerMB
	checkAll(t, []check{
		{"ReadMBSec", s.IO.ReadMBSec, 110 * mb / 10},
		{"HitsSec", s.IO.HitsSec, 99},
		// Background writer 30, backends 10, checkpoints 70.
		{"WriteMBSec", s.IO.WriteMBSec, 110 * mb / 10},
		{"FsyncsSec", s.IO.FsyncsSec, 0.1},
		{"MsPerRead", s.IO.MsPerRead, 2},

		{"BuffersBackendSec", s.Checkpoints.BuffersBackendSec, 1},
		{"WAL.WritesSec", s.WAL.WritesSec, 4},
	})
	if !math.IsNaN(s.IO.MsPerWrite) {
		t.Error("15 write latency must be unavailable")
	}
	if s.Detail.IOByProcess != nil {
		t.Error("IOByProcess on 15, which has no pg_stat_io")
	}
}

func TestModernIOLatencyUnavailableAcrossReset(t *testing.T) {
	prev, cur := pair(t, pgmo.PostgreSQL18)
	cur.IO[0].StatsReset = cur.IO[0].StatsReset.Add(time.Second)
	got := Derive(prev, cur).IO
	if !math.IsNaN(got.MsPerRead) || !math.IsNaN(got.MsPerWrite) {
		t.Errorf("latencies after pg_stat_io reset = read %v, write %v; want unavailable", got.MsPerRead, got.MsPerWrite)
	}
}

func TestPostgreSQL15WriteLatencyUnavailableAcrossIndependentResets(t *testing.T) {
	prev, cur := pair(t, pgmo.PostgreSQL15)
	cur.BgWriter.StatsReset = cur.BgWriter.StatsReset.Add(time.Second)
	if got := Derive(prev, cur).IO.MsPerWrite; !math.IsNaN(got) {
		t.Errorf("write latency after shared stats reset = %v, want unavailable", got)
	}

	prev, cur = pair(t, pgmo.PostgreSQL15)
	cur.Databases[1].StatsReset = cur.Databases[1].StatsReset.Add(time.Second)
	if got := Derive(prev, cur).IO.MsPerWrite; !math.IsNaN(got) {
		t.Errorf("write latency after database stats reset = %v, want unavailable", got)
	}
}

func TestPostgreSQL15WriteLatencyUnavailableWhenTimingChanges(t *testing.T) {
	prev, cur := pair(t, pgmo.PostgreSQL15)
	prev.IOTiming = false
	if got := Derive(prev, cur).IO.MsPerWrite; !math.IsNaN(got) {
		t.Errorf("write latency across track_io_timing change = %v, want unavailable", got)
	}
}

func TestPostgreSQL15WriteLatencyUnavailableWithZeroDenominator(t *testing.T) {
	prev, cur := pair(t, pgmo.PostgreSQL15)
	cur.BgWriter.BuffersBackend = prev.BgWriter.BuffersBackend
	if got := Derive(prev, cur).IO.MsPerWrite; !math.IsNaN(got) {
		t.Errorf("write latency with positive time and zero backend writes = %v, want unavailable", got)
	}
}

func TestDeriveCheckpointsAndWAL(t *testing.T) {
	prev, cur := pair(t, pgmo.PostgreSQL18)
	s := Derive(prev, cur)
	c, w := s.Checkpoints, s.WAL
	checkAll(t, []check{
		{"TimedSec", c.TimedSec, 0.1},
		{"RequestedSec", c.RequestedSec, 0.2},
		{"BuffersCheckpointSec", c.BuffersCheckpointSec, 7},
		{"WriteMsSec", c.WriteMsSec, 100},
		{"SyncMsSec", c.SyncMsSec, 10},
		{"BuffersCleanSec", c.BuffersCleanSec, 3},
		{"MaxWrittenCleanSec", c.MaxWrittenCleanSec, 0.1},
		{"BuffersAllocSec", c.BuffersAllocSec, 50},
		{"RecordsSec", w.RecordsSec, 1000},
		{"FullPageImagesSec", w.FullPageImagesSec, 10},
		{"MBSec", w.MBSec, 0.5},
		{"BuffersFullSec", w.BuffersFullSec, 0.3},
	})
}

// Rates are over the server's time between reads, not the client's: a slow
// round trip must not dilute them.
func TestDeriveUsesTheServersInterval(t *testing.T) {
	prev, cur := pair(t, pgmo.PostgreSQL18)
	cur.At = prev.At.Add(time.Minute) // the client saw a minute pass
	s := Derive(prev, cur)
	if !near(s.Databases.CommitsSec, 110) {
		t.Errorf("CommitsSec = %v, want 110 over the server's 10 seconds", s.Databases.CommitsSec)
	}
}

func TestLatencyAvailabilityIndependentOfMonitoringSetting(t *testing.T) {
	for _, version := range []pgmo.ServerVersion{pgmo.PostgreSQL15, pgmo.PostgreSQL16, pgmo.PostgreSQL17, pgmo.PostgreSQL18, pgmo.ServerVersion(190000)} {
		prev, cur := pair(t, version)
		prev.IOTiming, cur.IOTiming = false, false
		got := Derive(prev, cur).IO
		if math.IsNaN(got.MsPerRead) {
			t.Errorf("%v read unavailable", version)
		}
		if version == pgmo.PostgreSQL15 && !math.IsNaN(got.MsPerWrite) {
			t.Error("15 write available")
		}
		if version != pgmo.PostgreSQL15 && math.IsNaN(got.MsPerWrite) {
			t.Errorf("%v write unavailable", version)
		}
	}
}

func TestModernInvalidReadDoesNotHideWriteOrThroughput(t *testing.T) {
	prev, cur := pair(t, pgmo.PostgreSQL18)
	cur.IO[0].ReadTime = prev.IO[0].ReadTime - time.Millisecond
	sample := Derive(prev, cur)
	got := sample.IO
	for _, item := range sample.Detail.IOByProcess {
		if item.BackendType == cur.IO[0].BackendType && item.Object == cur.IO[0].Object && !math.IsNaN(item.MsPerRead) {
			t.Error("invalid process read latency was displayed")
		}
	}
	if !math.IsNaN(got.MsPerRead) || math.IsNaN(got.MsPerWrite) || got.ReadMBSec <= 0 {
		t.Errorf("got %+v", got)
	}
}

func TestMissingReadDenominator(t *testing.T) {
	prev, cur := pair(t, pgmo.PostgreSQL15)
	for i := range cur.Databases {
		cur.Databases[i].BlocksRead = prev.Databases[i].BlocksRead
	}
	if got := Derive(prev, cur).IO.MsPerRead; !math.IsNaN(got) {
		t.Errorf("got %v", got)
	}
}

func TestPostgres15ReadResetDoesNotHideThroughput(t *testing.T) {
	prev, cur := pair(t, pgmo.PostgreSQL15)
	cur.Databases[0].StatsReset = cur.Databases[0].StatsReset.Add(time.Second)
	got := Derive(prev, cur).IO
	if !math.IsNaN(got.MsPerRead) || got.WriteMBSec <= 0 {
		t.Errorf("got %+v", got)
	}
}

func TestModernMissingWriteDenominatorLeavesReadAvailable(t *testing.T) {
	prev, cur := pair(t, pgmo.PostgreSQL18)
	for i := range cur.IO {
		cur.IO[i].Writes = prev.IO[i].Writes
		cur.IO[i].WriteTime = prev.IO[i].WriteTime
	}
	got := Derive(prev, cur).IO
	if !math.IsNaN(got.MsPerWrite) || math.IsNaN(got.MsPerRead) {
		t.Errorf("got %+v", got)
	}
}
