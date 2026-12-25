package tui

import (
	"fmt"
	"math"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgms/internal/activity"
	"github.com/radix29/pgms/internal/tui/dashboard"
	"github.com/radix29/tuikit/charts"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/theme"
)

// Colour semantics, resolved once so metrics keep colours across refreshes and
// tabs: green work done (active sessions, commits, CPU), yellow writes and
// WAL, cyan reads, blue the cache and checkpoints, red pressure and failures
// (rollbacks, locks, backends writing their own buffers), purple temporary
// files and lightweight locks, neutral the idle.
func chartColors() (cyan, green, yellow, blue, red, purple, neutral tcell.Color) {
	p := theme.Active()
	return p.ChartCyan, p.ChartGreen, p.ChartYellow, p.ChartBlue, p.ChartRed, p.ChartPurple, p.ChartNeutral
}

// waitColors gives each wait category a fixed colour, indexed by
// activity.WaitCategory. The rare ones share the quiet colours; their labels
// tell them apart.
func waitColors() []tcell.Color {
	cyan, green, yellow, blue, red, purple, neutral := chartColors()
	other := otherWaitColor(green, neutral)
	return []tcell.Color{
		green,   // CPU
		purple,  // LWLock
		red,     // Lock
		yellow,  // IO
		blue,    // IPC
		cyan,    // BufferPin
		neutral, // Client
		neutral, // Timeout
		other,   // Extension
		other,   // Other
	}
}

// otherWaitColor is the grid colour, unless the palette's grid is as green as
// the CPU series (Classic's Activity Monitor grid), where it falls back to the
// neutral half-blended into the plot.
func otherWaitColor(green, neutral tcell.Color) tcell.Color {
	p := theme.Active()
	gr, gg, gb := p.ChartGrid.RGB()
	cr, cg, cb := green.RGB()
	if d := max(abs32(gr-cr), abs32(gg-cg), abs32(gb-cb)); d < 64 {
		return core.BlendColor(neutral, p.ChartPlotBg, 1, 2)
	}
	return p.ChartGrid
}

func abs32(v int32) int32 {
	if v < 0 {
		return -v
	}
	return v
}

// waitShorts are the categories' labels under a Sample column, which has
// about five columns for one.
var waitShorts = [len(activity.WaitCategoryNames)]string{"CPU", "LWLck", "Lock", "IO", "IPC", "Pin", "Clnt", "Tmout", "Ext", "Other"}

// sessionStateSeries are the client sessions by state, in stack order: the
// working first, so the column's lower part is the load. FastPath counts as
// active (it is working); Disabled (track_activities off) has no state to
// chart and is only in the Sessions total.
var sessionStateSeries = []struct {
	label, short string
	color        func() tcell.Color
	value        func(activity.SessionStats) float64
}{
	{"Active", "Active", func() tcell.Color { return theme.Active().ChartGreen },
		func(s activity.SessionStats) float64 { return s.Active + s.FastPath }},
	{"Idle in transaction", "In tx", func() tcell.Color { return theme.Active().ChartYellow },
		func(s activity.SessionStats) float64 { return s.IdleInTransaction }},
	{"Idle in transaction (aborted)", "Abort", func() tcell.Color { return theme.Active().ChartRed },
		func(s activity.SessionStats) float64 { return s.IdleInTransactionAborted }},
	{"Idle", "Idle", func() tcell.Color { return theme.Active().ChartNeutral },
		func(s activity.SessionStats) float64 { return s.Idle }},
}

// buildHistoryView turns the store into the History dashboard's series, oldest
// first.
func (am *ActivityMonitor) buildHistoryView() dashboard.HistoryView {
	cyan, green, yellow, blue, red, purple, _ := chartColors()
	st := &am.store

	series := func(label, short string, color tcell.Color, f func(activity.Sample) float64) charts.Series {
		return charts.Series{Label: label, Short: short, Color: color, Values: st.Series(f)}
	}

	sessions := make([]charts.Series, len(sessionStateSeries))
	for i, ss := range sessionStateSeries {
		sessions[i] = series(ss.label, ss.short, ss.color(),
			func(s activity.Sample) float64 { return ss.value(s.Sessions) })
	}

	v := dashboard.HistoryView{
		Times:    am.sampleTimes(),
		Sessions: sessions,
		Transactions: []charts.Series{
			series("Commits/sec", "Commit", green, func(s activity.Sample) float64 { return s.Databases.CommitsSec }),
			series("Rollbacks/sec", "Rollback", red, func(s activity.Sample) float64 { return s.Databases.RollbacksSec }),
		},
		CacheHit: []charts.Series{
			series("Cache hit %", "Hit %", blue, func(s activity.Sample) float64 { return s.Databases.CacheHitPct }),
		},
		Tuples: []charts.Series{
			series("Returned/sec", "Ret", cyan, func(s activity.Sample) float64 { return s.Databases.TuplesReturnedSec }),
			series("Fetched/sec", "Fetch", blue, func(s activity.Sample) float64 { return s.Databases.TuplesFetchedSec }),
			series("Written/sec", "Write", yellow, tuplesWrittenSec),
		},
		TempFiles: []charts.Series{
			series("Temp MB/sec", "Temp", purple, func(s activity.Sample) float64 { return s.Databases.TempMBSec }),
		},
		Waits: am.waitSeries(),
		IOThroughput: []charts.Series{
			series("Read MB/sec", "Read", cyan, func(s activity.Sample) float64 { return s.IO.ReadMBSec }),
			series("Write MB/sec", "Write", yellow, func(s activity.Sample) float64 { return s.IO.WriteMBSec }),
		},
		IOLatency: []charts.Series{
			series("ms/Read", "Read", cyan, func(s activity.Sample) float64 { return s.IO.MsPerRead }),
			series("ms/Write", "Write", yellow, func(s activity.Sample) float64 { return s.IO.MsPerWrite }),
		},
		BlockLookups: []charts.Series{
			series("Hits/sec", "Hits", blue, func(s activity.Sample) float64 { return s.Databases.BlocksHitSec }),
			series("Reads/sec", "Reads", red, func(s activity.Sample) float64 { return s.Databases.BlocksReadSec }),
		},
		BuffersWritten: []charts.Series{
			series("Checkpoints", "Ckpt", blue, func(s activity.Sample) float64 { return s.Checkpoints.BuffersCheckpointSec }),
			series("Background writer", "BgWriter", cyan, func(s activity.Sample) float64 { return s.Checkpoints.BuffersCleanSec }),
			series("Backends", "Backends", red, func(s activity.Sample) float64 { return s.Checkpoints.BuffersBackendSec }),
		},
		WAL: []charts.Series{
			series("WAL MB/sec", "WAL", yellow, func(s activity.Sample) float64 { return s.WAL.MBSec }),
		},
		WALWrites: []charts.Series{
			series("Writes/sec", "Writes", yellow, func(s activity.Sample) float64 { return s.WAL.WritesSec }),
			series("Syncs/sec", "Syncs", red, func(s activity.Sample) float64 { return s.WAL.SyncsSec }),
		},
	}

	latest, ok := st.Latest()
	if !ok {
		return v
	}
	if !latest.IOFromBlocks {
		// PostgreSQL 15's blocks carry no extends: a flat 0 would claim
		// none happened.
		v.IOThroughput = append(v.IOThroughput,
			series("Extend MB/sec", "Extend", green, func(s activity.Sample) float64 { return s.IO.ExtendMBSec }))
	}

	v.ActivityKPIs = []charts.KPI{
		{Label: "Sessions", Value: number(latest.Sessions.Clients())},
		{Label: "Active", Value: number(latest.Sessions.Active + latest.Sessions.FastPath)},
		{Label: "Blocked", Value: number(latest.Sessions.Blocked)},
	}
	if latest.Sessions.Hidden > 0 {
		v.ActivityKPIs = append(v.ActivityKPIs, charts.KPI{Label: "Hidden", Value: number(latest.Sessions.Hidden)})
	}
	v.ActivityKPIs = append(v.ActivityKPIs, charts.KPI{Label: "TPS", Value: number(latest.Databases.TransactionsSec())})
	v.WaitsKPIs = []charts.KPI{
		{Label: "Active Sessions", Value: number(latest.Load())},
		{Label: "CPU % of Active", Value: dashIfEmpty(cpuPctOfLoad(latest))},
	}
	v.IOKPIs = []charts.KPI{
		{Label: "Source", Value: ioSource(latest)},
		{Label: "Read MB/sec", Value: decimal(latest.IO.ReadMBSec)},
		{Label: "Write MB/sec", Value: decimal(latest.IO.WriteMBSec)},
	}
	timed, requested, span := am.checkpointCounts()
	v.CheckpointKPIs = []charts.KPI{
		{Label: "Checkpoints in " + span, Value: fmt.Sprintf("%s timed, %s requested", number(timed), number(requested))},
		{Label: "WAL Buffers Full/sec", Value: decimal(latest.WAL.BuffersFullSec)},
	}
	return v
}

// tuplesWrittenSec is the rows inserted, updated and deleted per second: one
// series, so the panel's legend fits beside the reads.
func tuplesWrittenSec(s activity.Sample) float64 {
	d := s.Databases
	return d.TuplesInsertedSec + d.TuplesUpdatedSec + d.TuplesDeletedSec
}

// cpuPctOfLoad is CPU's share of the working sessions, or "" with none
// working: a share of nothing is no figure.
func cpuPctOfLoad(s activity.Sample) string {
	load := s.Load()
	if load <= 0 {
		return ""
	}
	return number(s.Waits[activity.WaitCPU] / load * 100)
}

// ioSource names where the data I/O figures come from, as the server's
// release decides (activity.Sample.IOFromBlocks).
func ioSource(s activity.Sample) string {
	if s.IOFromBlocks {
		return "pg_stat_database"
	}
	return "pg_stat_io"
}

// checkpointCounts are the checkpoints started over the store's samples, by
// cause, and the span they cover worded for a KPI ("12 min"). Rates times
// their intervals, rounded: each is a whole checkpoint.
func (am *ActivityMonitor) checkpointCounts() (timed, requested float64, span string) {
	samples := am.store.Samples()
	for _, s := range samples {
		sec := s.Interval.Seconds()
		timed += s.Checkpoints.TimedSec * sec
		requested += s.Checkpoints.RequestedSec * sec
	}
	var d time.Duration
	if len(samples) > 1 {
		d = samples[len(samples)-1].At.Sub(samples[0].At)
	}
	return math.Round(timed), math.Round(requested), spanText(d)
}

// spanText words a sample span for a KPI label: whole minutes from one up,
// seconds below.
func spanText(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d sec", int(d.Seconds()))
	}
	return fmt.Sprintf("%d min", int(d.Minutes()))
}

// sampleTimes are the stored samples' clock times, aligned with every series,
// so a tooltip names the clicked column's moment.
func (am *ActivityMonitor) sampleTimes() []string {
	samples := am.store.Samples()
	return slicex.Map(samples, func(s activity.Sample) string { return s.At.Format("15:04:05") })
}

// waitSeries builds one stacked series per wait category in declaration order,
// so the stack is stable.
func (am *ActivityMonitor) waitSeries() []charts.Series {
	colors := waitColors()
	out := make([]charts.Series, 0, len(activity.WaitCategoryNames))
	for i, name := range activity.WaitCategoryNames {
		out = append(out, charts.Series{
			Label:  name,
			Short:  waitShorts[i],
			Color:  colors[i],
			Values: am.store.Series(func(s activity.Sample) float64 { return s.Waits[i] }),
		})
	}
	return out
}

// number formats a whole-number KPI (counts and rates read as counts).
func number(v float64) string { return fmt.Sprintf("%.0f", v) }

// decimal formats a fractional rate (MB/sec): one decimal.
func decimal(v float64) string { return fmt.Sprintf("%.1f", v) }

// dashIfEmpty is a History KPI's value, a dash for none: the section bar
// draws charts.KPI values as they are.
func dashIfEmpty(v string) string {
	if v == "" {
		return "—"
	}
	return v
}
