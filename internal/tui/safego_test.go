package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/layout"
)

// safego reports a panic and stops there, which is all that's needed for work
// that latched nothing. A background operation that dimmed a toolbar or set a
// "loading" flag before starting clears it in the callback it posts on
// completion — and a panic unwinds straight past that callback, so the latch
// survives for the object's lifetime with nothing on screen to say why. That
// is what safegoRepair's repair step exists to undo, and it must not cost the
// report: the status bar still has to name the operation that died.
//
// The mechanism's own rules (no repair after a clean return, the traceback
// label, fanOut's per-item recovery) are tested in tuikit's
// loop/runner_test.go; this pins pgms's wiring of it end to end.
func TestSafegoRepairReleasesTheLatchAndStillReportsThePanic(t *testing.T) {
	a := newTestApp()
	busy := true

	a.safegoRepair("reading the thing", func() { busy = false }, func() {
		panic("boom")
	})

	drainUntil(t, a, func() bool { return !busy }, "the repair step to run")
	drainUntil(t, a, func() bool { return strings.Contains(a.statusText, "reading the thing") },
		"the panic to reach the status bar")
}

// uiTimeout is how long a test waits for a goroutine's result before calling it
// lost. Only a failing test waits it out, so it is long: gossms's 2 s deadline
// failed on a loaded machine under -race.
const uiTimeout = 30 * time.Second

// drainUntil runs the app's queued UI callbacks until cond holds, or fails.
// A background operation reports back through postAndWake, and with no screen
// the wake half is a no-op — so a test plays the event loop's part itself.
func drainUntil(t *testing.T, a *App, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(uiTimeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		a.drainPending()
		time.Sleep(time.Millisecond)
	}
}

// newTestApp builds an App with no screen or event loop: a test drains its
// wake queue by hand (drainPending, drainUntil). It has what handleKey and
// handleMouse reach for without buildUI's menus and splitter.
func newTestApp() *App {
	a := &App{cfg: &config.Config{}}
	a.explorer = NewObjectExplorer(a)
	a.panels = layout.NewPanelManager()
	// The production framed manager: its Focused() is the root focus bit.
	a.panels.SetFramed(true)
	// As App.buildUI does; a nil one crashes instead of failing the assertion.
	a.contextMenu = new(controls.ContextMenu{})
	a.wireTasks()
	return a
}

// safego's whole job: a panic on the background goroutine reaches the status
// bar, naming the operation, instead of ending the process.
func TestSafegoReportsAPanic(t *testing.T) {
	a := newTestApp()
	a.safego("loading the catalog", func() { panic("boom") })
	drainUntil(t, a, func() bool {
		return strings.Contains(a.statusText, "loading the catalog") && strings.Contains(a.statusText, "boom")
	}, "the panic to reach the status bar")
}

// fanOut runs every item, recovers a panicking one on its own, and runs its
// repair before returning; the other items' results are all there.
func TestFanOutRecoversEachItem(t *testing.T) {
	a := newTestApp()
	const n = 3 * maxRowFetchConcurrency
	done := make([]bool, n)
	repaired := -1
	a.fanOut(n, "reading rows", func(i int) {
		if i == 5 {
			panic("row 5")
		}
		done[i] = true
	}, func(i int) { repaired = i })

	if repaired != 5 {
		t.Errorf("repair ran for %d, want 5, before fanOut returned", repaired)
	}
	for i, ok := range done {
		if !ok && i != 5 {
			t.Errorf("item %d never ran", i)
		}
	}
	drainUntil(t, a, func() bool { return strings.Contains(a.statusText, "row 5") },
		"the panic to reach the status bar")
}
