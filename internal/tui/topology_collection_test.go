package tui

import (
	"context"
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/topology"
	"github.com/radix29/tuikit/core"
)

// topologyPanicReader panics on its first read, as a driver can on a value
// newer than it knows.
type topologyPanicReader struct{ topologyBlockingReader }

func (*topologyPanicReader) Info(context.Context) (*pgmo.ServerInfo, error) {
	panic("unknown type")
}

// topologyChoicePanel is a hosted Topology panel choosing among the servers
// named, with the first one selected.
func topologyChoicePanel(t *testing.T, names ...string) *TopologyDashboard {
	t.Helper()
	a := newFrameApp(120, 36)
	for _, name := range names {
		a.connections = append(a.connections, &db.ServerConn{Opts: config.Connection{Host: name}})
	}
	d := NewTopologyDashboard(a)
	t.Cleanup(d.Close)
	a.panels.SetActiveIndex(a.panels.AddPanel(d))
	d.SetBounds(0, 0, 100, 30)
	d.grid.SetSelectedRow(0)
	d.toggleSelectedRow()
	return d
}

func topologyKey(d *TopologyDashboard, k tcell.Key, s string) {
	d.HandleKey(tcell.NewEventKey(k, s, tcell.ModNone))
}

func awaitTopology(t *testing.T, c <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(uiTimeout):
		t.Fatal(what)
	}
}

func newTopologyBlockingReader() *topologyBlockingReader {
	return &topologyBlockingReader{started: make(chan struct{}), canceled: make(chan struct{})}
}

// A pass landing while servers are being chosen is stored, and the grid goes
// on listing the servers: Space toggles the one its row names.
func TestTopologyPassLandingDuringTheChoiceKeepsItsRows(t *testing.T) {
	d := topologyChoicePanel(t, "alpha", "beta")
	d.modeSelect = false
	d.receive(topologyReading{snapshot: topologyNodes(2)})
	topologyKey(d, tcell.KeyRune, "s")
	d.collecting = true
	d.receive(topologyReading{snapshot: topologyNodes(5)})
	if d.collecting || len(d.snapshot.Nodes) != 5 {
		t.Fatalf("the pass was not stored: collecting %v, %d nodes", d.collecting, len(d.snapshot.Nodes))
	}
	c := core.NewBuffer(100, 30)
	d.Draw(c)
	screen := strings.Join(c.Rows(), "\n")
	if !strings.Contains(screen, "beta") || strings.Contains(screen, "node-") {
		t.Fatalf("the choice no longer lists the servers:\n%s", screen)
	}
	d.grid.SetSelectedRow(1)
	topologyKey(d, tcell.KeyRune, " ")
	if !d.registrations[1].selected {
		t.Fatal("Space did not toggle the server its row names")
	}

	// Enter with nothing chosen stays on the choice, rows included.
	topologyKey(d, tcell.KeyRune, " ")
	d.grid.SetSelectedRow(0)
	topologyKey(d, tcell.KeyRune, " ")
	topologyKey(d, tcell.KeyEnter, "")
	c = core.NewBuffer(100, 30)
	d.Draw(c)
	if screen = strings.Join(c.Rows(), "\n"); !d.modeSelect || !strings.Contains(screen, "beta") || strings.Contains(screen, "node-") {
		t.Fatalf("Enter with no server chosen replaced the choice:\n%s", screen)
	}
}

// Enter on a new choice cancels the running pass and starts over; what the
// cancelled one returns is dropped.
func TestTopologyEnterRestartsARunningPass(t *testing.T) {
	d := topologyChoicePanel(t, "alpha", "beta")
	first, second := newTopologyBlockingReader(), newTopologyBlockingReader()
	d.registrations[0].reader = first
	topologyKey(d, tcell.KeyEnter, "")
	awaitTopology(t, first.started, "the first pass did not start")

	topologyKey(d, tcell.KeyRune, "s")
	d.registrations[0].selected = false
	d.registrations[1].selected, d.registrations[1].reader = true, second
	topologyKey(d, tcell.KeyEnter, "")
	awaitTopology(t, first.canceled, "Enter did not cancel the running pass")
	awaitTopology(t, second.started, "Enter did not start a new pass")

	waitAndDrain(t, d.app) // the first pass's outcome
	if !d.collecting || d.hasSnapshot || d.err != nil {
		t.Fatalf("the cancelled pass was installed: collecting %v, snapshot %v, err %v", d.collecting, d.hasSnapshot, d.err)
	}
	d.cancelPass()
	waitAndDrain(t, d.app)
	if d.collecting || len(d.snapshot.Nodes) != 1 || d.snapshot.Nodes[0].Label != "beta" {
		t.Fatalf("the new pass was not installed: collecting %v, nodes %+v", d.collecting, d.snapshot.Nodes)
	}
}

// A panic while collecting, in a reader or in the pass itself, is reported and
// leaves the dashboard able to collect again.
func TestTopologyPanicLeavesTheDashboardUsable(t *testing.T) {
	out := log.Writer()
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(out) })
	drain := func(d *TopologyDashboard, done func() bool) {
		t.Helper()
		for deadline := time.Now().Add(uiTimeout); time.Now().Before(deadline); {
			d.app.drainPending()
			if done() {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("timed out: collecting %v, err %v, status %q", d.collecting, d.err, d.app.statusText)
	}

	d := topologyChoicePanel(t, "alpha")
	d.registrations[0].reader = &topologyPanicReader{}
	topologyKey(d, tcell.KeyEnter, "")
	drain(d, func() bool { return !d.collecting && strings.Contains(d.app.statusText, "Internal error") })
	if d.err != nil || len(d.snapshot.Errors) != 1 || !strings.Contains(d.snapshot.Errors[0].Message, "unknown type") {
		t.Fatalf("a reader's panic: err %v, errors %+v", d.err, d.snapshot.Errors)
	}

	d.collector = nil // the pass itself panics
	topologyKey(d, tcell.KeyF5, "")
	drain(d, func() bool { return !d.collecting && d.err != nil })
	if !d.stale {
		t.Error("the sample kept from before the panic is not marked stale")
	}

	d.collector = topology.NewCollector(topology.Config{})
	topologyKey(d, tcell.KeyF5, "")
	drain(d, func() bool { return !d.collecting && d.err == nil })
}

// Collapsed details draw nothing, where an empty box used to cross the row
// above the help line.
func TestTopologyCollapsedDetailsDrawNoBox(t *testing.T) {
	d := topologyGridPanel(t, 3)
	d.detailCollapsed = false
	d.SetBounds(0, 0, 100, 30)
	row := func(y int) string {
		c := core.NewBuffer(100, 30)
		d.Draw(c)
		return strings.TrimSpace(c.Rows()[y])
	}
	if !strings.HasPrefix(row(d.graphDetail.Y), "┌") {
		t.Fatal("fixture: open details draw no frame")
	}
	d.detailCollapsed = true
	d.SetBounds(0, 0, 100, 30)
	if got := row(d.graphDetail.Y - 1); got != "" {
		t.Fatalf("collapsed details draw %q", got)
	}
}
