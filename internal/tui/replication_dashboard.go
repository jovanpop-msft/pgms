package tui

import (
	"context"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/containers"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/layout"
	"github.com/radix29/tuikit/theme"
)

// replication_dashboard.go is the Replication Dashboard panel (P14.3):
// gossms's Always On dashboard (ag_dashboard.go at 1613e24866d7) ported to
// PostgreSQL's replication, read only. A header says whether the server is
// a primary or a standby and where it is in the WAL; three grids below list
// the WAL senders streaming from it with their lag, its replication slots
// with the WAL each holds back, and the subscriptions applying changes here
// with their workers and errors. Enter drills between them: a sender or a
// subscription to its slot, a slot to the process using it.
//
// gossms's dashboard has two grids, named top and bottom; this one has a
// grid per view PostgreSQL reports, so they are sections, indexed. Its
// refresh loop, rates, pause, deferred readings and input are gossms's.
// The rows are replication_dashboard_rows.go's, the layout and drawing
// replication_dashboard_draw.go's.
//
// Reads go through the Object Explorer connection's pool, as gossms's
// dashboard reads on its host connection; every view is cluster-wide.

// rdRates are the offered intervals; rdDefaultRate indexes the initial one.
// gossms's: each tick is several round trips.
var rdRates = []time.Duration{
	5 * time.Second,
	10 * time.Second,
	30 * time.Second,
	60 * time.Second,
}

var rdRateLabels = []string{"5 s", "10 s", "30 s", "60 s"}

const rdDefaultRate = 1

// rdTimeout bounds one refresh so ticks don't queue.
const rdTimeout = 30 * time.Second

// The sections, in panel order.
const (
	rdSenders = iota
	rdSlots
	rdSubscriptions
	rdSectionCount
)

// rdSection is one titled grid. rows backs the grid: a refresh of the same rows
// rewrites it in place instead of SetData, which resets scroll and
// selection every poll. keys says what each row is, so the cursor stays on it
// when the rows change.
type rdSection struct {
	title   string
	columns []string
	grid    *controls.DataGrid
	// node is the grid's slot in the panel's regions; its bounds exclude the
	// section bar above.
	node *containers.ReportNode
	rows [][]string
	keys []rdKey
}

// ReplicationDashboard is the cluster's replication dashboard hosted by
// layout.PanelManager, polling on its own goroutine until closed or
// disconnected.
type ReplicationDashboard struct {
	app  *App
	conn *db.ServerConn // the registered connection; owned by App, not by this panel

	rect   core.Rect
	active bool

	sections [rdSectionCount]*rdSection
	// regions composes the header, the sections and the hint row; its stops
	// are the section indexes. heights is what rdSplit gave each section's
	// grid at the last SetBounds.
	regions *containers.ReportRegions[int]
	heights []int

	// deferred holds a reading that arrived during a grid gesture or
	// overlay: rebuilding would cancel its owner and turn held motion into
	// a fresh press, or close the overlay. Installed once both have ended.
	deferred *rdReading

	// snap is the last reading, err the last refresh failure. A failed
	// refresh keeps the previous reading rather than blanking.
	snap rdSnapshot
	err  error

	// paused is atomic: written on the UI goroutine, read by the refresh
	// goroutine.
	paused atomic.Bool
	// kick forces an immediate refresh (F5), even while paused. Buffered,
	// sent non-blocking.
	kick chan struct{}
	// rateIdx indexes rdRates (atomic, like paused). rateCh wakes the
	// goroutine so a rate change applies immediately.
	rateIdx atomic.Int32
	rateCh  chan struct{}
	cancel  context.CancelFunc
}

// rdSnapshot is one reading.
type rdSnapshot struct {
	recovery *pgmo.RecoveryStatus
	// receiver is a standby's WAL receiver, nil when none runs.
	receiver     *pgmo.WALReceiver
	senders      []*pgmo.WALSender
	slots        []*pgmo.ReplicationSlot
	walRetention slotWALRetention
	subs         []rdSubscription
	at           time.Time
}

// rdSubscription is one pg_stat_subscription row — a worker, or a
// subscription none runs for — with its subscription's counters and
// catalog row (nil when the subscription went between the reads).
type rdSubscription struct {
	worker *pgmo.SubscriptionWorker
	stats  *pgmo.SubscriptionStats
	sub    *pgmo.Subscription
}

// rdReading is one refresh's outcome, as apply takes it.
type rdReading struct {
	snap rdSnapshot
	err  error
}

// ok reports whether the snapshot holds a reading.
func (s rdSnapshot) ok() bool { return s.recovery != nil }

// NewReplicationDashboard creates the panel and starts its refresh loop.
func NewReplicationDashboard(app *App, conn *db.ServerConn) *ReplicationDashboard {
	d := &ReplicationDashboard{
		app:  app,
		conn: conn,
		kick: make(chan struct{}, 1),
		// Buffered like kick: a rate change while a read is out must not
		// block the UI goroutine.
		rateCh: make(chan struct{}, 1),
	}
	d.sections = [rdSectionCount]*rdSection{
		rdSenders:       {title: "WAL senders", columns: rdSenderColumns},
		rdSlots:         {title: "Replication slots", columns: rdSlotColumns},
		rdSubscriptions: {title: "Subscriptions", columns: rdSubscriptionColumns},
	}
	for _, sec := range d.sections {
		sec.grid = newRDGrid(app)
		sec.grid.SetData(sec.columns, nil)
		sec.grid.SetStatus("Loading...")
	}
	d.initRegions()
	d.rateIdx.Store(rdDefaultRate)

	ctx, cancel := context.WithCancel(conn.Server.Context())
	d.cancel = cancel
	// safegoRepair: only run's refreshes replace the "Loading..."
	// placeholders, so a panic would leave them forever.
	app.safegoRepair("refreshing the replication dashboard", d.refreshPanicked, func() { d.run(ctx) })
	return d
}

// newRDGrid builds one section's grid, flush in the panel frame
// (docs/ui-rules.md § Panels).
func newRDGrid(app *App) *controls.DataGrid {
	g := controls.NewDataGrid()
	g.SetFrameEdges(true, true)
	g.SetStatusStyle(theme.StyleGridStatus)
	g.SetAutoAlign(listAutoAlign)
	g.OnCopyRequest = app.copyWithStatus
	g.SetMaxCellWidth(app.cfg.MaxCellLength + 2)
	g.SetCellTooltips(true)
	return g
}

// refreshPanicked replaces the placeholders after a refresh-loop panic.
func (d *ReplicationDashboard) refreshPanicked() {
	for _, sec := range d.sections {
		sec.grid.SetStatus("Refresh stopped unexpectedly — see the log for details.")
	}
}

func (d *ReplicationDashboard) Title() string { return "Dashboard: Replication" }

func (d *ReplicationDashboard) SetActive(v bool) {
	d.active = v
	d.regions.Focus(v)
}

// Close stops the refresh loop; the panel's context derives from the
// longer-lived connection's.
func (d *ReplicationDashboard) Close() { cancelIfSet(d.cancel) }

// rate is the interval the panel is currently polling at.
func (d *ReplicationDashboard) rate() time.Duration { return rdRates[d.rateIdx.Load()] }

// setRate selects an interval by index, returning false out of range so the
// key stays unhandled.
func (d *ReplicationDashboard) setRate(i int) bool {
	if i < 0 || i >= len(rdRates) {
		return false
	}
	d.rateIdx.Store(int32(i))
	select {
	case d.rateCh <- struct{}{}:
	default:
	}
	return true
}

// run is the refresh goroutine: read, then wait for tick, F5, rate change
// or close. A timer, since the interval can change mid-wait.
func (d *ReplicationDashboard) run(ctx context.Context) {
	d.refreshOnce(ctx) // the first reading is never skipped
	t := time.NewTimer(d.rate())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if !d.paused.Load() {
				d.refreshOnce(ctx)
			}
		case <-d.kick:
			// F5 overrides pause.
			d.refreshOnce(ctx)
		case <-d.rateCh:
			// A rate change only re-arms the wait; it takes no reading.
		}
		t.Stop()
		t.Reset(d.rate())
	}
}

func (d *ReplicationDashboard) refreshOnce(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, rdTimeout)
	defer cancel()
	snap, err := readReplication(ctx, d.conn.Server)
	d.app.postAndWake(func() { d.apply(snap, err) })
}

// readReplication takes one reading: where the server is in the WAL, then
// each view. Not one transaction — each view is the server's at its own
// moment, and each row carries the WAL position it was measured against —
// so a lag never mixes two reads. A standby's receiver is read only on a
// standby; a primary has none.
func readReplication(ctx context.Context, srv *pgmo.Server) (rdSnapshot, error) {
	rec, err := srv.RecoveryStatus(ctx)
	if err != nil {
		return rdSnapshot{}, err
	}
	snap := rdSnapshot{recovery: rec}
	if rec.InRecovery {
		if snap.receiver, err = srv.WALReceiver(ctx); err != nil {
			return rdSnapshot{}, err
		}
	}
	if snap.senders, err = srv.WALSenders(ctx); err != nil {
		return rdSnapshot{}, err
	}
	if snap.slots, err = srv.ReplicationSlots(ctx); err != nil {
		return rdSnapshot{}, err
	}
	snap.walRetention = readSlotWALRetention(ctx, srv)
	workers, err := srv.SubscriptionWorkers(ctx)
	if err != nil {
		return rdSnapshot{}, err
	}
	stats, err := srv.SubscriptionStats(ctx)
	if err != nil {
		return rdSnapshot{}, err
	}
	subs, err := srv.Subscriptions(ctx, pgmo.ObjectFilter{})
	if err != nil {
		return rdSnapshot{}, err
	}
	snap.subs = joinSubscriptions(workers, stats, subs)
	snap.at = time.Now()
	return snap, nil
}

// joinSubscriptions pairs each worker row with its subscription's counters
// and catalog row, by OID.
func joinSubscriptions(workers []*pgmo.SubscriptionWorker, stats []*pgmo.SubscriptionStats, subs []*pgmo.Subscription) []rdSubscription {
	byStats := make(map[pgmo.OID]*pgmo.SubscriptionStats, len(stats))
	for _, s := range stats {
		byStats[s.SubscriptionOID] = s
	}
	bySub := make(map[pgmo.OID]*pgmo.Subscription, len(subs))
	for _, s := range subs {
		bySub[s.OID] = s
	}
	return slicex.Map(workers, func(w *pgmo.SubscriptionWorker) rdSubscription {
		return rdSubscription{worker: w, stats: byStats[w.SubscriptionOID], sub: bySub[w.SubscriptionOID]}
	})
}

// apply installs a reading on the UI goroutine. A failed refresh records
// the error but keeps the previous reading and timestamp.
func (d *ReplicationDashboard) apply(snap rdSnapshot, err error) {
	if !d.app.panelHosted(d) {
		return // closed while the read was in flight
	}
	if d.regions.InteractionBusy() {
		d.deferred = &rdReading{snap, err}
		return
	}
	d.deferred = nil
	d.err = err
	if err != nil {
		if !d.snap.ok() {
			for _, sec := range d.sections {
				sec.grid.SetStatus("No data")
			}
		}
		return
	}
	d.showSnapshot(snap)
	// Re-split now that the row counts are known.
	d.SetBounds(d.rect.X, d.rect.Y, d.rect.W, d.rect.H)
}

// showSnapshot makes snap the current reading and fills the grids from it.
func (d *ReplicationDashboard) showSnapshot(snap rdSnapshot) {
	d.snap = snap
	d.setRows(d.sections[rdSenders], rdSenderRows(snap.senders), rdSenderKeys(snap.senders))
	d.setRows(d.sections[rdSlots], rdSlotRows(snap.slots, snap.walRetention), rdSlotKeys(snap.slots))
	d.setRows(d.sections[rdSubscriptions], rdSubscriptionRows(snap.subs), rdSubscriptionKeys(snap.subs))
}

// setRows updates a section's grid; keys are the rows' identities, one each.
// The same rows are rewritten in place, which keeps a selected block; otherwise
// the cursor goes to where its row is now (rdFindRow).
func (d *ReplicationDashboard) setRows(sec *rdSection, rows [][]string, keys []rdKey) {
	if slices.Equal(keys, sec.keys) {
		for i := range rows {
			copy(sec.rows[i], rows[i])
		}
		sec.grid.RefreshColumnWidths()
	} else {
		at := rdFindRow(sec.keys, sec.grid.SelectedRow(), keys)
		sec.rows, sec.keys = rows, keys
		// resetGrid rather than SetData: fixed columns, so dragged widths
		// survive.
		resetGrid(sec.grid, sec.columns, rows, at)
	}
	sec.grid.SetStatus(strconv.Itoa(len(rows)) + " rows")
}

// forceRefresh requests an immediate reading, non-blocking.
func (d *ReplicationDashboard) forceRefresh() {
	select {
	case d.kick <- struct{}{}:
	default:
	}
}

// showReplicationDashboardFor opens the Replication Dashboard of sc, from
// the replication nodes' Show Dashboard. One per connection: asking again
// raises it, as gossms's showAGDashboardFor.
func (a *App) showReplicationDashboardFor(sc *db.ServerConn) {
	if !a.requireConn(sc) {
		return
	}
	idx := a.panels.FindIndex(func(p layout.Panel) bool {
		d, ok := p.(*ReplicationDashboard)
		return ok && d.conn == sc
	})
	if idx < 0 {
		idx = a.panels.AddPanel(NewReplicationDashboard(a, sc))
	}
	a.panels.SetActiveIndex(idx)
	a.focusPanels()
}
