package tui

import (
	"slices"
	"time"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/tuikit/charts"
	"github.com/radix29/tuikit/theme"
)

// top_queries_history.go is the Top Queries panel's interval view: what
// pg_stat_statements lacks (it keeps counters since a reset, no intervals)
// made from two readings of it. The panel reads the cluster's statements
// every tqSampleEvery while it is open and keeps each reading, compactly;
// a window is the newest reading minus the latest one at least that old,
// and the per-statement history chart is the readings differenced one pair
// at a time (gossms's Window selector and Plot History, from Query Store's
// intervals). Pure state and arithmetic: the reads are in
// top_queries_panel_load.go.

// tqSampleEvery is how often the panel reads the statements in the
// background while it is open.
const tqSampleEvery = time.Minute

// tqWindow is one entry of the Window selector: how far back the ranking
// reads; back 0 is the counters as they stand (since the last reset).
type tqWindow struct {
	label string
	back  time.Duration
}

// tqWindows are the ranges the Window selector offers, gossms's. One table
// rather than a label list beside a duration list.
var tqWindows = []tqWindow{
	{"Since reset", 0},
	{"5 m", 5 * time.Minute},
	{"15 m", 15 * time.Minute},
	{"1 h", time.Hour},
	{"4 h", 4 * time.Hour},
	{"12 h", 12 * time.Hour},
	{"24 h", 24 * time.Hour},
	{"7 d", 7 * 24 * time.Hour},
	{"30 d", 30 * 24 * time.Hour},
}

// tqRetention is how long a reading is kept: the longest window.
const tqRetention = 30 * 24 * time.Hour

// tqMinGap is the least spacing of the readings kept at an age: every one
// for the last hour, one in a quarter hour to a day, one in four hours
// beyond — a month of readings stays a few hundred however busy the server.
func tqMinGap(age time.Duration) time.Duration {
	switch {
	case age < time.Hour:
		return 30 * time.Second
	case age < 24*time.Hour:
		return 15 * time.Minute
	}
	return 4 * time.Hour
}

// tqKey is one statement: pg_stat_statements' own identity.
type tqKey struct {
	db, role pgmo.OID
	query    int64
	top      bool
}

// tqCounters are the additive counters a window can difference, and the
// time the entry began counting (to see one reset and reborn between two
// readings).
type tqCounters struct {
	calls, plans, rows          int64
	exec, plan                  time.Duration
	hit, read, dirtied, written int64
	temp                        int64
	walRecords, walBytes        int64
	since                       time.Time
}

// tqCountersOf is st's differenceable counters.
func tqCountersOf(st *pgmo.StatementStats) tqCounters {
	return tqCounters{
		calls: st.Calls, plans: st.Plans, rows: st.Rows,
		exec: st.TotalExecTime, plan: st.TotalPlanTime,
		hit: st.SharedBlocksHit, read: st.SharedBlocksRead,
		dirtied: st.SharedBlocksDirtied, written: st.SharedBlocksWritten,
		temp:       st.TempBlocksRead + st.TempBlocksWritten,
		walRecords: st.WALRecords, walBytes: st.WALBytes,
		since: st.StatsSince,
	}
}

// sub is c less base: what happened between the two readings. An entry
// reset since (its counting began later, or a counter went backwards) did
// everything it now shows after base, so it is c whole.
func (c tqCounters) sub(base tqCounters) tqCounters {
	if c.calls < base.calls || c.plans < base.plans || c.exec < base.exec ||
		(!c.since.IsZero() && !c.since.Equal(base.since)) {
		return c
	}
	return tqCounters{
		calls: c.calls - base.calls, plans: c.plans - base.plans, rows: c.rows - base.rows,
		exec: c.exec - base.exec, plan: c.plan - base.plan,
		hit: c.hit - base.hit, read: c.read - base.read,
		dirtied: c.dirtied - base.dirtied, written: c.written - base.written,
		temp:       c.temp - base.temp,
		walRecords: c.walRecords - base.walRecords, walBytes: c.walBytes - base.walBytes,
		since: c.since,
	}
}

// add is c plus d, for a chart bucket holding several intervals.
func (c tqCounters) add(d tqCounters) tqCounters {
	c.calls += d.calls
	c.plans += d.plans
	c.rows += d.rows
	c.exec += d.exec
	c.plan += d.plan
	c.hit += d.hit
	c.read += d.read
	c.dirtied += d.dirtied
	c.written += d.written
	c.temp += d.temp
	c.walRecords += d.walRecords
	c.walBytes += d.walBytes
	return c
}

// stats is c as a StatementStats of st's identity — the shape the orders'
// value functions, the grid and the details pane take. Only the counters a
// window differences are set; a mean is the total over the calls.
func (c tqCounters) stats(st *pgmo.StatementStats) *pgmo.StatementStats {
	out := &pgmo.StatementStats{
		RoleOID: st.RoleOID, Role: st.Role, DatabaseOID: st.DatabaseOID, Database: st.Database,
		TopLevel: st.TopLevel, QueryID: st.QueryID, Query: st.Query,
		StatsSince: st.StatsSince, SampledAt: st.SampledAt,
		Calls: c.calls, Plans: c.plans, Rows: c.rows,
		TotalExecTime: c.exec, TotalPlanTime: c.plan,
		SharedBlocksHit: c.hit, SharedBlocksRead: c.read,
		SharedBlocksDirtied: c.dirtied, SharedBlocksWritten: c.written,
		TempBlocksRead: c.temp,
		WALRecords:     c.walRecords, WALBytes: c.walBytes,
	}
	if c.calls > 0 {
		out.MeanExecTime = c.exec / time.Duration(c.calls)
	}
	if c.plans > 0 {
		out.MeanPlanTime = c.plan / time.Duration(c.plans)
	}
	return out
}

// tqSnap is one reading of every statement: when, the extension's last
// reset, and the counters by statement.
type tqSnap struct {
	at    time.Time
	reset time.Time
	m     map[tqKey]tqCounters
}

// tqKeyOf is st's key, false for a statement whose identity the server
// withholds (every one of a role collapses into query id 0).
func tqKeyOf(st *pgmo.StatementStats) (tqKey, bool) {
	if st.DetailsHidden || st.QueryID == 0 {
		return tqKey{}, false
	}
	return tqKey{st.DatabaseOID, st.RoleOID, st.QueryID, st.TopLevel}, true
}

// tqSnapOf is the reading of stats taken at at; hidden counts the entries
// left out.
func tqSnapOf(at, reset time.Time, stats []*pgmo.StatementStats) (s *tqSnap, hidden int) {
	s = &tqSnap{at: at, reset: reset, m: make(map[tqKey]tqCounters, len(stats))}
	for _, st := range stats {
		k, ok := tqKeyOf(st)
		if !ok {
			hidden++
			continue
		}
		s.m[k] = tqCountersOf(st)
	}
	return s, hidden
}

// tqHistory is the readings kept, oldest first. UI goroutine only.
type tqHistory struct {
	snaps []*tqSnap
}

// latest is the newest reading, nil when there is none.
func (h *tqHistory) latest() *tqSnap {
	if len(h.snaps) == 0 {
		return nil
	}
	return h.snaps[len(h.snaps)-1]
}

// add keeps s as the newest reading. A reset of the whole extension since the
// last reading ends what came before: nothing earlier can be differenced
// against the new counters. Older readings are then thinned and aged out.
func (h *tqHistory) add(s *tqSnap) {
	if last := h.latest(); last != nil && !s.reset.Equal(last.reset) && !s.reset.IsZero() {
		h.snaps = nil
	}
	h.snaps = append(h.snaps, s)
	kept := h.snaps[:0]
	var prev *tqSnap
	for i, sn := range h.snaps {
		age := s.at.Sub(sn.at)
		if age > tqRetention {
			continue
		}
		if prev != nil && i != len(h.snaps)-1 && sn.at.Sub(prev.at) < tqMinGap(age) {
			continue
		}
		kept = append(kept, sn)
		prev = sn
	}
	clear(h.snaps[len(kept):])
	h.snaps = kept
}

// baseline is the reading a window of back is differenced against: the
// latest one at least back older than cur, or, when the history does not go
// back that far, the oldest — covered false then, and the caller says how
// much it does cover. nil when cur is the only reading.
func (h *tqHistory) baseline(cur *tqSnap, back time.Duration) (base *tqSnap, covered bool) {
	for _, sn := range h.snaps {
		if sn == cur || !sn.at.Before(cur.at) {
			break
		}
		if base == nil {
			base = sn // the oldest, until a closer one qualifies
		}
		if cur.at.Sub(sn.at) >= back {
			base, covered = sn, true
		}
	}
	return base, covered
}

// tqInterval is the statements' activity between two readings, by key:
// every statement of cur, less its counters in base (a statement absent from
// base started after it).
func tqInterval(cur, base *tqSnap, k tqKey) (tqCounters, bool) {
	c, ok := cur.m[k]
	if !ok {
		return tqCounters{}, false
	}
	if b, ok := base.m[k]; ok {
		return c.sub(b), true
	}
	return c, true
}

// tqSeries is one statement's history, on a uniform time axis for the chart.
type tqSeries struct {
	queryID  int64
	series   []charts.Series
	interval time.Duration
	newest   time.Time
	// note says why there is nothing to plot.
	note string
}

// empty reports whether there is nothing to plot.
func (d tqSeries) empty() bool { return len(d.series) == 0 }

// chart is the plot for this data.
func (d tqSeries) chart() charts.HistoryChart {
	// The colour follows the live palette without rebuilding (gossms 2f6a416).
	for i := range d.series {
		d.series[i].Color = theme.Active().ChartCyan
	}
	label := ""
	if !d.newest.IsZero() {
		label = d.newest.Format("01-02 15:04")
	}
	return charts.HistoryChart{Series: d.series, Interval: d.interval, TimeLabel: label}
}

// tqSeriesBuckets is the history chart's resolution.
const tqSeriesBuckets = 60

// series is the value of st's ordering over the window back (the whole
// history for 0), one point per bucket of the span: each pair of readings'
// activity falls into the bucket its later reading is in, and a bucket's
// value is o's of the counters it gathered — so a mean is the buckets'
// total over its calls, not a sum of means. Pure memory: the readings were
// taken while the panel was open.
func (h *tqHistory) series(st *pgmo.StatementStats, o tqOrder, back time.Duration) tqSeries {
	out := tqSeries{queryID: st.QueryID}
	k, ok := tqKeyOf(st)
	cur := h.latest()
	if !ok || cur == nil || len(h.snaps) < 2 {
		out.note = "Not enough readings yet — the history grows a point a minute while the panel is open"
		return out
	}
	span := back
	if first := h.snaps[0]; back <= 0 || cur.at.Sub(first.at) < back {
		span = cur.at.Sub(first.at)
	}
	if span <= 0 {
		out.note = "Not enough readings yet — the history grows a point a minute while the panel is open"
		return out
	}
	width := span / tqSeriesBuckets
	if width <= 0 {
		width = time.Second
	}
	start := cur.at.Add(-width * tqSeriesBuckets)
	buckets := make([]tqCounters, tqSeriesBuckets)
	seen := false
	for i := 1; i < len(h.snaps); i++ {
		a, b := h.snaps[i-1], h.snaps[i]
		if !b.at.After(start) {
			continue
		}
		d, ok := tqInterval(b, a, k)
		if !ok || d.calls <= 0 {
			continue
		}
		idx := min(int(b.at.Sub(start)/width), tqSeriesBuckets-1)
		buckets[idx] = buckets[idx].add(d)
		seen = true
	}
	if !seen {
		out.note = "The statement did not run in this window"
		return out
	}
	vals := slicex.Map(buckets, func(c tqCounters) float64 { return o.value(c.stats(st)) })
	out.series = []charts.Series{{Label: o.label, Short: "1", Values: vals}}
	out.interval, out.newest = width, cur.at
	return out
}

// tqRank orders rows by o, highest first, ties by query id as the server's
// own ranking; rows with nothing to rank (a zero value) are dropped.
func tqRank(rows []*pgmo.StatementStats, o tqOrder, limit int) []*pgmo.StatementStats {
	rows = slices.DeleteFunc(rows, func(st *pgmo.StatementStats) bool { return o.value(st) <= 0 })
	slices.SortStableFunc(rows, func(a, b *pgmo.StatementStats) int {
		switch va, vb := o.value(a), o.value(b); {
		case va > vb:
			return -1
		case va < vb:
			return 1
		}
		switch {
		case a.QueryID < b.QueryID:
			return -1
		case a.QueryID > b.QueryID:
			return 1
		}
		return 0
	})
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	return rows
}
