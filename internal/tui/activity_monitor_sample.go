package tui

import (
	"cmp"
	"slices"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgms/internal/activity"
	"github.com/radix29/pgms/internal/tui/dashboard"
	"github.com/radix29/tuikit/charts"
)

// maxWaitEvents is how many wait events the Sample's list names: the rows
// its panel has.
const maxWaitEvents = 10

// maxDatabaseBars is how many databases the I/O panel names while bars stay
// readable.
const maxDatabaseBars = 5

// buildSampleView draws the store's newest sample, so Sample and History
// describe the same instant.
func (am *ActivityMonitor) buildSampleView() dashboard.SampleView {
	latest, ok := am.store.Latest()
	if !ok {
		return dashboard.SampleView{}
	}
	cyan, green, yellow, blue, red, _, _ := chartColors()
	d, ses := latest.Databases, latest.Sessions

	states := make([]charts.Bar, len(sessionStateSeries))
	for i, ss := range sessionStateSeries {
		states[i] = charts.Bar{Label: ss.label, Short: ss.short, Value: ss.value(ses), Color: ss.color()}
	}
	timed, requested, _ := am.checkpointCounts()

	v := dashboard.SampleView{
		Sessions:      number(ses.Clients()),
		Blocked:       number(ses.Blocked),
		TPS:           number(d.TransactionsSec()),
		TempMB:        decimal(d.TempMBSec),
		SessionStates: dashboard.BarPanel{Bars: states},
		Transactions: dashboard.BarPanel{Bars: []charts.Bar{
			{Label: "Commits/sec", Short: "Commit", Value: d.CommitsSec, Color: green},
			{Label: "Rollbacks/sec", Short: "Rollback", Value: d.RollbacksSec, Color: red},
		}},
		CacheHit: dashboard.BarPanel{Bars: []charts.Bar{
			{Label: "Cache hit %", Short: "Hit %", Value: d.CacheHitPct, Color: blue},
		}},
		Tuples: dashboard.BarPanel{Bars: []charts.Bar{
			{Label: "Returned/sec", Short: "Ret", Value: d.TuplesReturnedSec, Color: cyan},
			{Label: "Fetched/sec", Short: "Fetch", Value: d.TuplesFetchedSec, Color: blue},
			{Label: "Inserted/sec", Short: "Ins", Value: d.TuplesInsertedSec, Color: green},
			{Label: "Updated/sec", Short: "Upd", Value: d.TuplesUpdatedSec, Color: yellow},
			{Label: "Deleted/sec", Short: "Del", Value: d.TuplesDeletedSec, Color: red},
		}},

		Load:       number(latest.Load()),
		CPUPct:     cpuPctOfLoad(latest),
		Waits:      dashboard.BarPanel{Bars: waitBars(latest)},
		WaitEvents: dashboard.BarPanel{Bars: waitEventBars(latest)},

		ReadMB:  decimal(latest.IO.ReadMBSec),
		WriteMB: decimal(latest.IO.WriteMBSec),
		IOThroughput: dashboard.BarPanel{Bars: []charts.Bar{
			{Label: "Read MB/sec", Short: "Read", Value: latest.IO.ReadMBSec, Color: cyan},
			{Label: "Write MB/sec", Short: "Write", Value: latest.IO.WriteMBSec, Color: yellow},
		}},
		IOLatency: dashboard.BarPanel{Bars: []charts.Bar{
			{Label: "ms/Read", Short: "Read", Value: latest.IO.MsPerRead, Color: cyan},
			{Label: "ms/Write", Short: "Write", Value: latest.IO.MsPerWrite, Color: yellow},
		}},

		DatabaseReads: dashboard.BarPanel{Bars: databaseReadBars(latest)},

		TimedCheckpoints:     number(timed),
		RequestedCheckpoints: number(requested),
		WALMB:                decimal(latest.WAL.MBSec),
		BuffersWritten: dashboard.BarPanel{Bars: []charts.Bar{
			{Label: "Checkpoints", Short: "Ckpt", Value: latest.Checkpoints.BuffersCheckpointSec, Color: blue},
			{Label: "Background writer", Short: "BgWriter", Value: latest.Checkpoints.BuffersCleanSec, Color: cyan},
			{Label: "Backends", Short: "Backends", Value: latest.Checkpoints.BuffersBackendSec, Color: red},
		}},
		WAL: dashboard.BarPanel{Bars: []charts.Bar{
			{Label: "Records/sec", Short: "Records", Value: latest.WAL.RecordsSec, Color: yellow},
			{Label: "Full-page images/sec", Short: "FPI", Value: latest.WAL.FullPageImagesSec, Color: red},
		}},
		WALWrites: dashboard.BarPanel{Bars: []charts.Bar{
			{Label: "Writes/sec", Short: "Writes", Value: latest.WAL.WritesSec, Color: yellow},
			{Label: "Syncs/sec", Short: "Syncs", Value: latest.WAL.SyncsSec, Color: red},
		}},
	}
	if ses.Hidden > 0 {
		v.Hidden = number(ses.Hidden)
	}
	if !latest.IOFromBlocks {
		// As History: PostgreSQL 15's blocks carry no extends.
		v.IOThroughput.Bars = append(v.IOThroughput.Bars,
			charts.Bar{Label: "Extend MB/sec", Short: "Extend", Value: latest.IO.ExtendMBSec, Color: green})
	}
	return v
}

// waitBars is one bar per wait category: the sessions working at the read
// that wait on it.
func waitBars(s activity.Sample) []charts.Bar {
	colors := waitColors()
	bars := make([]charts.Bar, 0, len(activity.WaitCategoryNames))
	for i, name := range activity.WaitCategoryNames {
		bars = append(bars, charts.Bar{Label: name, Short: waitShorts[i], Value: s.Waits[i], Color: colors[i]})
	}
	return bars
}

// waitEventBars names the commonest wait events of the newest sample, most
// first, in their category's colour, from its Detail.
func waitEventBars(s activity.Sample) []charts.Bar {
	if s.Detail == nil {
		return nil
	}
	colors := waitColors()
	events := s.Detail.WaitEvents[:min(len(s.Detail.WaitEvents), maxWaitEvents)]
	return slicex.Map(events, func(e activity.WaitEvent) charts.Bar {
		return charts.Bar{Label: e.Label(), Value: float64(e.Sessions), Color: colors[e.Category]}
	})
}

// databaseReadBars names the databases reading most blocks from outside
// shared buffers, from the newest sample's Detail. Ties break by name: on an
// idle server every row reads 0, and an order on the rate alone would name
// different databases on every refresh.
func databaseReadBars(s activity.Sample) []charts.Bar {
	if s.Detail == nil {
		return nil
	}
	cyan, _, _, _, _, _, _ := chartColors()
	busiest := slices.Clone(s.Detail.PerDatabase)
	slices.SortFunc(busiest, func(a, b activity.DatabaseActivity) int {
		return cmp.Or(cmp.Compare(b.BlocksReadSec, a.BlocksReadSec), strings.Compare(a.Database, b.Database))
	})
	busiest = busiest[:min(len(busiest), maxDatabaseBars)]
	return slicex.Map(busiest, func(db activity.DatabaseActivity) charts.Bar {
		return charts.Bar{Label: db.Database, Value: db.BlocksReadSec, Color: cyan}
	})
}
