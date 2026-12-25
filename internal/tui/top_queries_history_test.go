package tui

import (
	"testing"
	"time"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
)

var tqT0 = time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)

func tqStmt(id int64, calls int64, execMs int64) *pgmo.StatementStats {
	return &pgmo.StatementStats{
		DatabaseOID: 5, RoleOID: 10, QueryID: id, TopLevel: true, Query: "select",
		Calls: calls, TotalExecTime: time.Duration(execMs) * time.Millisecond,
		StatsSince: tqT0.Add(-time.Hour),
	}
}

func tqReading(at time.Duration, stmts ...*pgmo.StatementStats) *tqSnap {
	s, _ := tqSnapOf(tqT0.Add(at), tqT0.Add(-time.Hour), stmts)
	return s
}

func TestTQHistoryBaselinePicksTheLatestReadingOldEnough(t *testing.T) {
	var h tqHistory
	for _, m := range []int{0, 1, 2, 3, 4, 5, 6} {
		h.add(tqReading(time.Duration(m)*time.Minute, tqStmt(1, int64(m), 0)))
	}
	cur := h.latest()
	base, covered := h.baseline(cur, 5*time.Minute)
	if !covered || base.at != tqT0.Add(time.Minute) {
		t.Fatalf("5 m baseline = %v covered %v, want minute 1", base.at.Sub(tqT0), covered)
	}
	base, covered = h.baseline(cur, time.Hour)
	if covered || base.at != tqT0 {
		t.Fatalf("1 h baseline = %v covered %v, want the oldest, uncovered", base.at.Sub(tqT0), covered)
	}
	var one tqHistory
	one.add(tqReading(0, tqStmt(1, 1, 0)))
	if b, _ := one.baseline(one.latest(), time.Minute); b != nil {
		t.Fatal("a lone reading has nothing to difference against")
	}
}

func TestTQCountersSubHandlesAResetAndANewStatement(t *testing.T) {
	base := tqCountersOf(tqStmt(1, 100, 1000))
	cur := tqCountersOf(tqStmt(1, 130, 1600))
	if d := cur.sub(base); d.calls != 30 || d.exec != 600*time.Millisecond {
		t.Fatalf("diff = %+v", d)
	}
	// Reset in between: the counters went backwards, so all of it is new.
	if d := tqCountersOf(tqStmt(1, 5, 50)).sub(base); d.calls != 5 {
		t.Fatalf("after a reset calls = %d, want 5", d.calls)
	}
	// Reborn with more calls than before: told by StatsSince.
	reborn := tqCountersOf(tqStmt(1, 500, 9000))
	reborn.since = tqT0
	if d := reborn.sub(base); d.calls != 500 {
		t.Fatalf("reborn calls = %d, want 500", d.calls)
	}
	k, _ := tqKeyOf(tqStmt(2, 1, 1))
	if d, ok := tqInterval(tqReading(0, tqStmt(2, 7, 7)), tqReading(-time.Minute), k); !ok || d.calls != 7 {
		t.Fatalf("a statement new since the baseline counts whole, got %+v %v", d, ok)
	}
}

func TestTQHistoryDropsReadingsBeforeAFullReset(t *testing.T) {
	var h tqHistory
	h.add(tqReading(0, tqStmt(1, 10, 10)))
	h.add(tqReading(time.Minute, tqStmt(1, 20, 20)))
	after, _ := tqSnapOf(tqT0.Add(2*time.Minute), tqT0.Add(90*time.Second), nil)
	h.add(after)
	if len(h.snaps) != 1 {
		t.Fatalf("%d readings kept across a reset, want 1", len(h.snaps))
	}
}

func TestTQHistoryThinsOldReadingsAndAgesThemOut(t *testing.T) {
	var h tqHistory
	// A reading a minute for two days.
	for m := 0; m <= 2*24*60; m++ {
		h.add(tqReading(time.Duration(m)*time.Minute, tqStmt(1, int64(m), 0)))
	}
	if n := len(h.snaps); n > 60*2+96+10 {
		t.Fatalf("%d readings kept for two days, thinning is not working", n)
	}
	cur := h.latest()
	if h.snaps[len(h.snaps)-2].at.Sub(cur.at) != -time.Minute {
		t.Fatal("the recent readings must all be kept")
	}
	h.add(tqReading(40*24*time.Hour, tqStmt(1, 1, 0)))
	if h.snaps[0].at.Before(h.latest().at.Add(-tqRetention)) {
		t.Fatal("a reading older than the retention was kept")
	}
}

func TestTQRankOrdersDropsAndLimits(t *testing.T) {
	rows := []*pgmo.StatementStats{tqStmt(3, 5, 0), tqStmt(1, 9, 0), tqStmt(2, 9, 0), tqStmt(4, 0, 0)}
	got := tqRank(rows, tqOrders[2], 3) // Calls
	ids := slicex.Map(got, func(st *pgmo.StatementStats) int64 { return st.QueryID })
	if len(ids) != 3 || ids[0] != 1 || ids[1] != 2 || ids[2] != 3 {
		t.Fatalf("ranking = %v, want [1 2 3] (calls desc, ties by id, zero dropped)", ids)
	}
}

func TestTQSeriesBucketsTheIntervalsAndMeansAreRatios(t *testing.T) {
	var h tqHistory
	// 10 minutes, a reading a minute; one call a minute taking 100 ms, then
	// from minute 6 four calls a minute at 50 ms each.
	calls, exec := int64(0), int64(0)
	for m := 0; m <= 10; m++ {
		if m > 0 && m <= 5 {
			calls, exec = calls+1, exec+100
		} else if m > 5 {
			calls, exec = calls+4, exec+200
		}
		h.add(tqReading(time.Duration(m)*time.Minute, tqStmt(1, calls, exec)))
	}
	st := tqStmt(1, calls, exec)
	calls15 := h.series(st, tqOrders[2], 0)
	if calls15.empty() || len(calls15.series[0].Values) != tqSeriesBuckets {
		t.Fatalf("series = %+v", calls15)
	}
	var total float64
	for _, v := range calls15.series[0].Values {
		total += v
	}
	if total != float64(calls) {
		t.Fatalf("buckets sum to %v calls, want %d", total, calls)
	}
	mean := h.series(st, tqOrders[1], 0)
	var maxMean float64
	for _, v := range mean.series[0].Values {
		maxMean = max(maxMean, v)
	}
	if maxMean < 49 || maxMean > 101 {
		t.Fatalf("a bucket's mean time is %v ms, want between the two phases' 50 and 100", maxMean)
	}
	if s := h.series(tqStmt(9, 1, 1), tqOrders[2], 0); !s.empty() || s.note == "" {
		t.Fatal("a statement that never ran must say so, not draw an empty axis")
	}
}
