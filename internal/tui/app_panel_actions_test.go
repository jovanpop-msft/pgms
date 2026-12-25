package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/dialogs"
	"github.com/radix29/tuikit/tuikittest"
)

// A file named on the command line opens in a disconnected query panel
// before the Connect dialog, and the first server connected dials it once.
func TestStartupFileOpensDisconnectedAndConnectsOnFirstConnect(t *testing.T) {
	path := filepath.Join(t.TempDir(), "script.sql")
	if err := os.WriteFile(path, []byte("select 1;\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := newTestApp()
	a.OpenAtStartup(path)
	a.openStartupFile()
	qp := a.activeQueryPanel()
	if qp == nil || qp != a.startupPanel {
		t.Fatalf("active query panel %p, startupPanel %p: want the startup file's panel", qp, a.startupPanel)
	}
	if qp.filePath != path || qp.editor.Text() != "select 1;\n" || qp.conn != nil || qp.Dirty() || qp.Title() != "script.sql" {
		t.Errorf("panel: filePath %q, text %q, conn %v, dirty %v, title %q", qp.filePath, qp.editor.Text(), qp.conn, qp.Dirty(), qp.Title())
	}

	// Refused at once: only the dial's start is checked.
	sc := &db.ServerConn{Opts: config.Connection{Host: "127.0.0.1", Port: 1}}
	a.connectStartupPanel(sc)
	if qp.connectingTo == "" {
		t.Error("the first connect did not dial the startup panel")
	}
	if a.startupPanel != nil {
		t.Error("startupPanel kept after the first connect; a second would dial again")
	}
}

// Save writes the file back in the shape it was opened in: a UTF-16 file
// with CRLF line ends stays one.
func TestSaveKeepsTheFilesEncodingAndLineEnds(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "q.sql")
	// UTF-16LE with a BOM: "a\r\nb\r\n".
	src := []byte{0xFF, 0xFE, 'a', 0, '\r', 0, '\n', 0, 'b', 0, '\r', 0, '\n', 0}
	if err := os.WriteFile(path, src, 0o644); err != nil {
		t.Fatal(err)
	}
	a := newTestApp()
	qp := a.openPath(path)
	if qp == nil || qp.editor.Text() != "a\nb\n" {
		t.Fatalf("opened %v", qp)
	}
	qp.editor.SetText("a\nc\n")
	if !qp.Dirty() {
		t.Fatal("an edit left the panel clean")
	}
	a.saveQuery(false)
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := []byte{0xFF, 0xFE, 'a', 0, '\r', 0, '\n', 0, 'c', 0, '\r', 0, '\n', 0}
	if string(got) != string(want) || qp.Dirty() {
		t.Errorf("saved % x (dirty %v), want % x", got, qp.Dirty(), want)
	}
}

// A picture file opens in the Picture Viewer by its bytes, whatever its
// extension.
func TestOpenPathSniffsAPicture(t *testing.T) {
	path := filepath.Join(t.TempDir(), "image.sql")
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR")
	if err := os.WriteFile(path, png, 0o644); err != nil {
		t.Fatal(err)
	}
	a := newTestApp()
	if qp := a.openPath(path); qp != nil {
		t.Fatal("a PNG opened as a query")
	}
	pp, ok := a.panels.ActivePanel().(*PicturePanel)
	if !ok || pp.filePath != path {
		t.Fatalf("active panel %T, want a picture panel on %s", a.panels.ActivePanel(), path)
	}
	drainUntil(t, a, func() bool { return !pp.loading }, "the decode")
}

// Closing an unsaved panel asks Save / Don't Save / Cancel: Cancel keeps it,
// No closes it unsaved, Yes saves first.
func TestCloseAsksToSaveUnsavedText(t *testing.T) {
	a, qp := newQueryApp(t)
	installDialog(a, dialogs.NewFileDialog())
	qp.editor.SetText("select 1")
	answer := func(tabs int) {
		t.Helper()
		a.closeActivePanel()
		cd := a.confirmDialog()
		if !cd.Visible() || !strings.Contains(cd.Message(), "unsaved changes") {
			t.Fatalf("no save prompt: %q", cd.Message())
		}
		for range tabs {
			cd.HandleKey(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
		}
		cd.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone))
	}
	answer(2) // Cancel
	if !a.panelHosted(qp) {
		t.Fatal("Cancel closed the panel")
	}
	answer(0) // Yes: the Save dialog, then the write closes it
	path := filepath.Join(t.TempDir(), "kept.sql")
	a.fileDialog().OnChoose(path)
	if got, err := os.ReadFile(path); err != nil || string(got) != "select 1" || a.panelHosted(qp) {
		t.Fatalf("Yes: file %q (%v), panel hosted %v", got, err, a.panelHosted(qp))
	}

	qp = a.openQueryWithText(nil, "", "select 2")
	answer(1) // No
	if a.panelHosted(qp) {
		t.Error("No kept the panel")
	}
}

// Quitting asks about unsaved text too, and quits once it is answered.
func TestQuitAsksToSaveUnsavedText(t *testing.T) {
	a, qp := newQueryApp(t)
	qp.editor.SetText("select 1")
	if a.requestQuit() || a.wake.Closed() {
		t.Fatal("quit without asking")
	}
	cd := a.confirmDialog()
	if !cd.Visible() || !strings.Contains(cd.Message(), "Save before exiting") {
		t.Fatalf("prompt %q", cd.Message())
	}
	cd.HandleKey(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	cd.HandleKey(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModNone)) // No
	if !a.wake.Closed() {
		t.Error("answering No did not quit")
	}
}

// openThroughDialog runs File > Open and types names, each joined to dir and
// quoted, into the dialog's name field as a typed list, then confirms.
func openThroughDialog(t *testing.T, a *App, dir string, names ...string) {
	t.Helper()
	a.openQueryFile()
	a.handleEvent(tuikittest.Key(tcell.KeyTab)) // list -> name field
	list := slicex.Map(names, func(n string) string { return `"` + filepath.Join(dir, n) + `"` })
	for _, r := range strings.Join(list, " ") {
		a.handleEvent(tuikittest.Rune(r))
	}
	a.handleEvent(tuikittest.Key(tcell.KeyEnter))
	if a.fileDialog().Visible() {
		t.Fatal("the Open dialog stayed open")
	}
}

// writeQueryFiles writes name -> text files into a new temp dir.
func writeQueryFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// panelsFor returns the query panels showing dir's file name.
func panelsFor(a *App, dir, name string) []*QueryPanel {
	var out []*QueryPanel
	for i := range a.panels.Count() {
		if qp, ok := a.panels.PanelAt(i).(*QueryPanel); ok && qp.filePath == filepath.Join(dir, name) {
			out = append(out, qp)
		}
	}
	return out
}

// Keyboard only, through the App's key routing: Down to a.sql, Ctrl+Down
// twice keeps it picked while the cursor moves to c.sql, Space adds c.sql,
// and Enter opens the two, not b.sql between them.
func TestOpenQueryFileKeyboardPicksFilesApart(t *testing.T) {
	a, _ := newStatusTestApp(t, 120, 40)
	dir := writeQueryFiles(t, map[string]string{"a.sql": "SELECT 'a'", "b.sql": "SELECT 'b'", "c.sql": "SELECT 'c'"})
	a.openQueryFile()
	a.handleEvent(tuikittest.Key(tcell.KeyTab)) // list -> name field
	for _, r := range dir + string(filepath.Separator) {
		a.handleEvent(tuikittest.Rune(r))
	}
	a.handleEvent(tuikittest.Key(tcell.KeyEnter)) // enters dir, focuses the list on ".."
	a.handleEvent(tuikittest.Key(tcell.KeyDown))
	a.handleEvent(tuikittest.Key(tcell.KeyDown, tcell.ModCtrl))
	a.handleEvent(tuikittest.Key(tcell.KeyDown, tcell.ModCtrl))
	a.handleEvent(tuikittest.Rune(' '))
	a.handleEvent(tuikittest.Key(tcell.KeyEnter))
	if a.fileDialog().Visible() {
		t.Fatal("the Open dialog stayed open")
	}
	for name, want := range map[string]int{"a.sql": 1, "b.sql": 0, "c.sql": 1} {
		if n := len(panelsFor(a, dir, name)); n != want {
			t.Fatalf("%s open in %d panels, want %d; status %q", name, n, want, a.statusText)
		}
	}
}

// Choosing many files again stats each file once per Open, not every open
// panel's file once per chosen file (1,000 already-open files took 28s).
func TestOpenQueryFileManyAlreadyOpenIsNotQuadratic(t *testing.T) {
	a, _ := newStatusTestApp(t, 120, 40)
	dir := t.TempDir()
	var paths []string
	for i := range 400 {
		p := filepath.Join(dir, fmt.Sprintf("q%04d.sql", i))
		if err := os.WriteFile(p, []byte("SELECT 1"), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	a.openPaths(paths)
	start := time.Now()
	a.openPaths(paths)
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("re-choosing 400 open files took %v", took)
	}
	if a.statusText != "400 files already open" {
		t.Fatalf("status %q", a.statusText)
	}
}

// Up to manyFilesToOpen files open at once; more ask first, with No focused,
// so the Enter of a Ctrl+A in a big folder opens nothing by itself.
func TestOpenQueryFileAsksBeforeOpeningMany(t *testing.T) {
	a, _ := newStatusTestApp(t, 120, 40)
	files := map[string]string{}
	var names []string
	for i := range manyFilesToOpen + 1 {
		n := fmt.Sprintf("q%02d.sql", i)
		files[n] = "SELECT 1"
		names = append(names, n)
	}
	count := a.panels.Count()
	openThroughDialog(t, a, writeQueryFiles(t, files), names[:manyFilesToOpen]...)
	if a.confirmDialog().Visible() || a.panels.Count() != count+manyFilesToOpen {
		t.Fatalf("%d files: asked %v, panels %d -> %d", manyFilesToOpen, a.confirmDialog().Visible(), count, a.panels.Count())
	}

	count = a.panels.Count()
	dir := writeQueryFiles(t, files)
	openThroughDialog(t, a, dir, names...)
	if !a.confirmDialog().Visible() || !strings.Contains(a.confirmDialog().Message(), "Open 21 files?") ||
		!strings.Contains(a.confirmDialog().Message(), "max_connections") {
		t.Fatalf("%d files did not ask: %q", len(names), a.confirmDialog().Message())
	}
	confirm := a.confirmDialog()
	confirm.HandleKey(tuikittest.Key(tcell.KeyEnter))
	if a.confirmDialog().Visible() || a.panels.Count() != count {
		t.Fatalf("Enter on the question: visible %v, panels %d -> %d", a.confirmDialog().Visible(), count, a.panels.Count())
	}

	openThroughDialog(t, a, dir, names...)
	confirm.HandleKey(tuikittest.Key(tcell.KeyLeft)) // No -> Yes
	confirm.HandleKey(tuikittest.Key(tcell.KeyEnter))
	if a.panels.Count() != count+len(names) || a.statusText != "Opened 21 files" {
		t.Fatalf("Yes: panels %d -> %d, status %q", count, a.panels.Count(), a.statusText)
	}
}

// File > Open takes several files at once: each opens in its own panel, the
// last one active, and the status line counts them; a file that fails to
// read is counted and named, not lost under a later "Opened".
func TestOpenQueryFileOpensSeveralFiles(t *testing.T) {
	a, _ := newStatusTestApp(t, 120, 40)
	dir := writeQueryFiles(t, map[string]string{"a.sql": "SELECT 'a'", "b.sql": "SELECT 'b'"})

	openThroughDialog(t, a, dir, "a.sql", "b.sql")
	qa, qb := panelsFor(a, dir, "a.sql"), panelsFor(a, dir, "b.sql")
	if len(qa) != 1 || len(qb) != 1 {
		t.Fatalf("opened a.sql %d times, b.sql %d times", len(qa), len(qb))
	}
	if qa[0].editor.Text() != "SELECT 'a'" || qb[0].editor.Text() != "SELECT 'b'" {
		t.Fatalf("texts %q, %q", qa[0].editor.Text(), qb[0].editor.Text())
	}
	if a.activeQueryPanel() != qb[0] {
		t.Fatal("the last chosen file is not the active panel")
	}
	if a.statusText != "Opened 2 files" {
		t.Fatalf("status %q", a.statusText)
	}

	openThroughDialog(t, a, dir, "missing.sql", "c.sql")
	if !strings.HasPrefix(a.statusText, "Opened 0 of 2 files; open failed:") || !strings.Contains(a.statusText, "missing.sql") {
		t.Fatalf("status %q", a.statusText)
	}

	// A .json that does not parse as a plan is text, so it opens and counts.
	if err := os.WriteFile(filepath.Join(dir, "bad.json"), []byte("not a plan"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "d.sql"), []byte("SELECT 'd'"), 0o644); err != nil {
		t.Fatal(err)
	}
	count := a.panels.Count()
	openThroughDialog(t, a, dir, "bad.json", "d.sql")
	if a.panels.Count() != count+2 || len(panelsFor(a, dir, "bad.json")) != 1 {
		t.Fatalf("panels %d -> %d, want bad.json as text and d.sql added", count, a.panels.Count())
	}
	if a.statusText != "Opened 2 files" {
		t.Fatalf("status %q", a.statusText)
	}

	// A file that is not valid UTF-8 opens, and the summary keeps its warning
	// (saving rewrites the undecodable bytes) rather than replacing it.
	if err := os.WriteFile(filepath.Join(dir, "latin1.sql"), []byte("SELECT 'caf\xe9'"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "e.sql"), []byte("SELECT 'e'"), 0o644); err != nil {
		t.Fatal(err)
	}
	openThroughDialog(t, a, dir, "latin1.sql", "e.sql")
	if want := "Opened 2 files; 1 not valid UTF-8 (first latin1.sql): unreadable bytes shown as � (File > Reopen as Windows-1252)"; a.statusText != want {
		t.Fatalf("status %q, want %q", a.statusText, want)
	}
}

// Opening files that are already open does not give them a second editor:
// their panel is reused, unsaved edits and all, only the new file opens,
// and the status line says how many were open already. The same holds for
// one file, and for another path to the same file.
func TestOpenQueryFileDoesNotOpenAFileTwice(t *testing.T) {
	a, _ := newStatusTestApp(t, 120, 40)
	dir := writeQueryFiles(t, map[string]string{"a.sql": "SELECT 'a'", "b.sql": "SELECT 'b'", "c.sql": "SELECT 'c'"})
	openThroughDialog(t, a, dir, "a.sql", "b.sql")
	qa := panelsFor(a, dir, "a.sql")[0]
	qa.editor.SetText("SELECT 'edited'")
	count := a.panels.Count()

	openThroughDialog(t, a, dir, "a.sql", "b.sql", "c.sql")
	if got := a.panels.Count(); got != count+1 {
		t.Fatalf("panels %d -> %d, want only c.sql added", count, got)
	}
	for _, name := range []string{"a.sql", "b.sql", "c.sql"} {
		if n := len(panelsFor(a, dir, name)); n != 1 {
			t.Fatalf("%s is open in %d panels", name, n)
		}
	}
	if qa.editor.Text() != "SELECT 'edited'" {
		t.Fatalf("the open a.sql lost its edit: %q", qa.editor.Text())
	}
	if a.statusText != "Opened 1 of 3 files; 2 already open" {
		t.Fatalf("status %q", a.statusText)
	}

	openThroughDialog(t, a, dir, "a.sql")
	if a.panels.Count() != count+1 || a.activeQueryPanel() != qa {
		t.Fatalf("reopening a.sql: %d panels, active is a.sql %v", a.panels.Count(), a.activeQueryPanel() == qa)
	}
	if !strings.HasPrefix(a.statusText, "Already open:") {
		t.Fatalf("status %q", a.statusText)
	}
	openThroughDialog(t, a, dir, "a.sql", "b.sql")
	if a.statusText != "2 files already open" {
		t.Fatalf("reopening two open files: status %q", a.statusText)
	}

	// A second name for a.sql (a hard link) is the same file too.
	if err := os.Link(filepath.Join(dir, "a.sql"), filepath.Join(dir, "alias.sql")); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	openThroughDialog(t, a, dir, "alias.sql")
	if a.panels.Count() != count+1 || a.activeQueryPanel() != qa {
		t.Fatalf("alias.sql opened a new panel: %d panels", a.panels.Count())
	}
}

// The already-open check stats another panel's file only on the chosen
// file's own volume: a panel from a share that is now unreachable must not
// stall File > Open of a local file for the network timeout.
func TestMayBeSameFileOnlyOnOneVolume(t *testing.T) {
	if filepath.VolumeName(`C:\x.sql`) == "" {
		t.Skip("no volume names on this filesystem")
	}
	for _, tt := range []struct {
		a, b string
		want bool
	}{
		{`C:\temp\a.sql`, `c:\TEMP\A.sql`, true},
		{`C:\temp\a.sql`, `D:\temp\a.sql`, false},
		{`C:\temp\a.sql`, `\\fileserver\scripts\report.sql`, false},
		{`\\fileserver\scripts\a.sql`, `\\FILESERVER\Scripts\b.sql`, true},
		{`\\fileserver\scripts\a.sql`, `\\fileserver\other\a.sql`, false},
	} {
		if got := mayBeSameFile(tt.a, tt.b); got != tt.want {
			t.Errorf("mayBeSameFile(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
		}
	}
}

// A plan and a picture already open are raised too, among several files and
// for a file named on the command line.
func TestOpenRaisesAnOpenPlanAndPicture(t *testing.T) {
	a, _ := newStatusTestApp(t, 120, 40)
	dir := writeQueryFiles(t, map[string]string{
		"plan.json": loadTestPlan(t).JSON,
		"image.png": "\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR",
	})
	openThroughDialog(t, a, dir, "plan.json", "image.png")
	pic, ok := a.panels.ActivePanel().(*PicturePanel)
	if !ok || a.statusText != "Opened 2 files" {
		t.Fatalf("active %T, status %q", a.panels.ActivePanel(), a.statusText)
	}
	drainUntil(t, a, func() bool { return !pic.loading }, "the decode")
	count := a.panels.Count()

	openThroughDialog(t, a, dir, "image.png", "plan.json")
	if _, ok := a.panels.ActivePanel().(*PlanPanel); !ok || a.panels.Count() != count || a.statusText != "2 files already open" {
		t.Fatalf("active %T, panels %d -> %d, status %q", a.panels.ActivePanel(), count, a.panels.Count(), a.statusText)
	}
	a.OpenAtStartup(filepath.Join(dir, "image.png"))
	a.openStartupFile()
	if a.panels.ActivePanel() != pic || a.panels.Count() != count || a.startupPanel != nil {
		t.Fatalf("startup file: active %T, panels %d -> %d", a.panels.ActivePanel(), count, a.panels.Count())
	}
}

// A new query is Q1, Q2, …, short so more tabs fit; a file opened from disk is
// titled with its own name, whole (gossms d1c62f1).
func TestNewQueriesAreShortlyNumberedAndFilesKeepTheirName(t *testing.T) {
	a, _ := newStatusTestApp(t, 120, 40)
	a.newQueryPanel()
	a.newQueryPanel()
	if got := a.activeQueryPanel().Title(); got != "Q2" {
		t.Errorf("second new query = %q, want Q2", got)
	}
	path := filepath.Join(t.TempDir(), "monthly sales report.sql")
	if err := os.WriteFile(path, []byte("SELECT 1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if qp := a.openPath(path); qp == nil || qp.Title() != "monthly sales report.sql" {
		t.Errorf("opened file title = %v, want its file name", qp)
	}
}
