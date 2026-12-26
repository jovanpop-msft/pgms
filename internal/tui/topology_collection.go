package tui

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/radix29/pgms/internal/topology"
)

// topology_collection.go is a collection pass: starting one, and installing its outcome.

// topologyReading is one collection pass's outcome, as receive takes it.
type topologyReading struct {
	snapshot topology.Snapshot
	err      error
}

func newTopologyCollector(app *App) *topology.Collector {
	return topology.NewCollector(topology.Config{OnPanic: app.reportPanic})
}

// beginCollection starts a pass over the selected registrations. While one is
// running, only a new choice of servers starts over: that pass is cancelled
// and its outcome dropped.
func (d *TopologyDashboard) beginCollection() {
	if d.closed.Load() || d.collecting && !d.modeSelect {
		return
	}
	if !d.modeSelect {
		d.refreshRegistrations(nil)
	}
	connections := d.selectedConnections()
	if len(connections) == 0 {
		d.err = fmt.Errorf("no registered connections remain selected")
		if d.hasSnapshot {
			d.snapshot = markTopologySnapshotStale(d.snapshot, d.err)
			d.stale = true
			d.refreshTopologyRows()
		}
		d.grid.SetStatus(d.err.Error())
		return
	}
	if d.collecting {
		d.cancelPass()
		d.deferred = nil
		// The cancelled pass holds its collector until its readers return.
		d.collector = newTopologyCollector(d.app)
	}
	chosen := d.modeSelect
	d.modeSelect = false
	d.SetBounds(d.bounds.X, d.bounds.Y, d.bounds.W, d.bounds.H)
	d.collecting = true
	d.err = nil
	if chosen {
		d.refreshTopologyRows() // the grid still lists the servers to choose
	}
	d.grid.SetStatus(fmt.Sprintf("Collecting from %d selected registrations…", len(connections)))
	ctx, cancel := context.WithCancel(d.ctx)
	d.cancelPass = cancel
	d.passID++
	pass, collector := d.passID, d.collector
	finish := func(r topologyReading) {
		if pass == d.passID {
			d.receive(r)
		}
	}
	d.app.safegoRepair("collecting the replication topology", func() {
		finish(topologyReading{err: errors.New("the collection stopped on an internal error")})
	}, func() {
		defer cancel()
		snapshot, err := collector.Refresh(ctx, connections)
		d.app.postAndWake(func() { finish(topologyReading{snapshot, err}) })
	})
}

// receive installs a finished pass, or holds it while a mouse gesture or an
// open popup owns the rows it would replace (gossms 3ae4024): the held motion
// would become a press on the new rows, the popup act on another one. The
// pass counts as collecting until then.
func (d *TopologyDashboard) receive(r topologyReading) {
	if d.closed.Load() || !d.app.panelHosted(d) {
		return
	}
	if d.panes.Held() || d.OverlayActive() {
		d.deferred = &r
		return
	}
	d.deferred = nil
	d.collecting = false
	d.cancelPass = nil
	d.err = r.err
	if err := r.err; err != nil {
		if d.hasSnapshot {
			d.snapshot = markTopologySnapshotStale(d.snapshot, err)
			d.stale = true
		}
		d.refreshTopologyRows()
		switch {
		case d.modeSelect: // the status line is the choice's
		case d.hasSnapshot:
			d.grid.SetStatus("Refresh failed; last sample is stale: " + errorLine(err.Error()))
		default:
			d.grid.SetStatus("Collection failed: " + errorLine(err.Error()))
		}
		return
	}
	snapshot := r.snapshot
	if d.hasSnapshot {
		snapshot = topology.MarkUnobservedAsStale(d.snapshot, snapshot)
	}
	d.snapshot, d.hasSnapshot = snapshot, true
	d.pruneTopologyLabels()
	d.stale = false
	d.refreshTopologyRows()
}

// routed hands an event's outcome back, installing a held pass once the
// gesture and the popup that held it have both ended.
func (d *TopologyDashboard) routed(handled bool) bool {
	if d.deferred != nil {
		d.receive(*d.deferred)
	}
	return handled
}

// Keep historical labels while the corresponding observation is retained.
func (d *TopologyDashboard) pruneTopologyLabels() {
	labels := make(map[string]string)
	for _, r := range d.registrations {
		labels[r.id] = r.label
	}
	for _, rel := range d.snapshot.Relationships {
		for _, id := range append([]string{rel.FromID, rel.ToID}, rel.Candidates...) {
			if label, ok := d.knownLabels[id]; ok {
				labels[id] = label
			}
		}
	}
	d.knownLabels = labels
}

func markTopologySnapshotStale(snapshot topology.Snapshot, cause error) topology.Snapshot {
	stale := snapshot
	stale.Nodes = append([]topology.Node(nil), snapshot.Nodes...)
	for i := range stale.Nodes {
		if snapshot.Nodes[i].Results != nil {
			stale.Nodes[i].Results = make(map[topology.Family]topology.FamilyResult, len(snapshot.Nodes[i].Results))
			for family, result := range snapshot.Nodes[i].Results {
				stale.Nodes[i].Results[family] = result
			}
		}
	}
	stale.Relationships = append([]topology.Relationship(nil), snapshot.Relationships...)
	for i := range stale.Relationships {
		stale.Relationships[i].Evidence = append([]string(nil), stale.Relationships[i].Evidence...)
		if stale.Relationships[i].State != topology.LinkStale {
			stale.Relationships[i].State = topology.LinkStale
			stale.Relationships[i].Confidence = topology.Stale
			stale.Relationships[i].StaleAt = time.Now()
			stale.Relationships[i].Evidence = append(stale.Relationships[i].Evidence, "latest dashboard refresh failed: "+cause.Error())
		}
	}
	return stale
}
