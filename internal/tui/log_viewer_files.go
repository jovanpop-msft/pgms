package tui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/radix29/gokit/fileutil"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/maintenance"
	"github.com/radix29/tuikit/containers"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/layout"
)

// log_viewer_files.go is how a file is chosen (format menu, file menu, the
// multi-file checklist), plus Export and the App-level entry points.

// showFormatMenu pops the format selector under its toolbar cell: the
// formats the directory holds files of, or the collector writes.
func (lv *LogViewer) showFormatMenu() {
	formats := lv.offeredFormats()
	if len(formats) == 0 {
		lv.popMenu(logToolFormat, []controls.MenuItem{
			{Label: "(log list not loaded — Refresh)", Action: lv.Refresh},
		})
		return
	}
	lv.popMenu(logToolFormat, controls.ChoiceItems(formats, lv.format, pgmo.LogFormat.String,
		func(f pgmo.LogFormat) {
			if f != lv.format {
				lv.ShowFormat(f)
			}
		}))
}

// offeredFormats are the formats with a listed file or a current one, in
// logFormats order.
func (lv *LogViewer) offeredFormats() []pgmo.LogFormat {
	var out []pgmo.LogFormat
	for _, f := range logFormats {
		if slices.ContainsFunc(lv.files, func(lf *pgmo.LogFile) bool { return lf.Format == f }) ||
			(lv.info != nil && lv.info.Current[f] != "") {
			out = append(out, f)
		}
	}
	return out
}

// formatFiles are the listed files of the format on screen, newest first.
func (lv *LogViewer) formatFiles() []*pgmo.LogFile {
	var out []*pgmo.LogFile
	for _, f := range lv.files {
		if f.Format == lv.format {
			out = append(out, f)
		}
	}
	return out
}

// showLogFileMenu pops the file selector for the format on screen. With
// nothing listed it offers Refresh rather than an empty menu that looks like
// a server with no log. Picking a file here always narrows to that one file;
// merging is the checklist reached from the last entry.
func (lv *LogViewer) showLogFileMenu() {
	files := lv.formatFiles()
	if len(files) == 0 {
		lv.popMenu(logToolFile, []controls.MenuItem{
			{Label: "(log list not loaded — Refresh)", Action: lv.Refresh},
		})
		return
	}
	items := make([]controls.MenuItem, 0, len(files)+2)
	for _, f := range files {
		name := f.Name
		label := lv.logFileLabel(f)
		// Every selected file is bulleted: with three merged, one bullet would
		// misdescribe the grid.
		if slices.Contains(lv.sel, name) {
			label = controls.ChoiceMark + label
		}
		items = append(items, controls.MenuItem{Label: label, Action: func() { lv.ShowFiles([]string{name}) }})
	}
	items = append(items,
		controls.MenuItem{Divider: true},
		controls.MenuItem{Label: "Select Files...", Action: lv.showLogFileChecklist})
	lv.popMenu(logToolFile, items)
}

// logFileLabel names a file in the selector and checklist: its name, size,
// last write and whether the collector writes it now.
func (lv *LogViewer) logFileLabel(f *pgmo.LogFile) string {
	label := f.Name
	if !f.Modified.IsZero() {
		label += "  " + maintenance.Size(f.Size) + ", " + formatTime(f.Modified)
	}
	if lv.info != nil && lv.info.IsCurrent(f) {
		label += "  (current)"
	}
	return label
}

// showLogFileChecklist pops the multi-file picker: one tickable row per file
// of the format, then Select All / Clear, then the entry that reads the
// ticked set. Toggles edit a draft, so dismissing the menu leaves the grid
// describing the files it actually holds.
func (lv *LogViewer) showLogFileChecklist() {
	lv.filesChecklist.SetConfig(containers.ChecklistConfig[string]{
		Values:        lv.checklistFiles,
		Label:         lv.checklistFileLabel,
		Mode:          containers.ChecklistStaged,
		Seed:          func() []string { return lv.sel },
		Commit:        lv.ShowFiles,
		CommitLabel:   checklistApplyLabel,
		CommitEnabled: func(names []string) bool { return len(names) > 0 },
		CommitReason:  func([]string) string { return "tick at least one file" },
		Extra: func() []controls.MenuItem {
			return []controls.MenuItem{
				{Divider: true},
				{Label: "Select All", KeepOpen: true, Action: func() { lv.filesChecklist.SetDraft(lv.checklistFiles()) }},
				{Label: "Clear", KeepOpen: true, Action: lv.filesChecklist.ClearDraft},
				{Divider: true},
			}
		},
		Empty: func() []controls.MenuItem {
			return []controls.MenuItem{{Label: "(log list not loaded — Refresh)", Action: lv.Refresh}}
		},
	})
	x, y := lv.Tools.MenuAnchor(logToolFile, lv.Bounds())
	if err := lv.filesChecklist.Show(lv.app.contextMenu, x, y); err != nil {
		lv.app.setStatus(err.Error())
	}
}

// checklistFiles are the names of the listed files of the format on screen.
func (lv *LogViewer) checklistFiles() []string {
	files := lv.formatFiles()
	return slicex.Map(files, func(f *pgmo.LogFile) string { return f.Name })
}

// checklistFileLabel labels a file by name, as the file selector does.
func (lv *LogViewer) checklistFileLabel(name string) string {
	if f := logFileNamed(lv.files, name); f != nil {
		return lv.logFileLabel(f)
	}
	return name
}

// checklistApplyLabel names what the checklist's last entry will read, so the
// count is visible before the menu closes.
func checklistApplyLabel(names []string) string {
	if len(names) == 1 {
		return "Read " + names[0]
	}
	return fmt.Sprintf("Read %d files", len(names))
}

// popMenu shows items as tool i's menu (ToolRow.ShowMenu).
func (lv *LogViewer) popMenu(i int, items []controls.MenuItem) {
	lv.Tools.ShowMenu(lv.app.contextMenu, i, lv.Bounds(), items)
}

// export writes the entries currently shown (the filtered set, not the whole
// file) to a tab-separated file.
func (lv *LogViewer) export() {
	if len(lv.shown) == 0 {
		lv.app.setStatus("Nothing to export")
		return
	}
	name := "server-log.txt"
	switch {
	case lv.multiFile():
		name = fmt.Sprintf("server-log-%dfiles.txt", len(lv.sel))
	case len(lv.sel) == 1:
		name = strings.TrimSuffix(lv.sel[0], "."+logFileExt(lv.sel[0])) + ".txt"
	}
	lv.app.fileDialog().ShowSave("Export Log", name, func(path string) {
		// Rendered on the UI goroutine, with only the write off it: filterShown
		// reuses shown's backing array.
		text := lv.exportText()
		n := len(lv.shown)
		lv.app.safego("exporting the server log", func() {
			err := fileutil.WriteAtomic(path, []byte(text), 0o644)
			lv.app.postAndWake(func() {
				if err != nil {
					lv.app.setStatus(fmt.Sprintf("Export failed: %v", err))
					return
				}
				lv.app.setStatus(fmt.Sprintf("Exported %d entries to %s", n, path))
			})
		})
		lv.app.setStatus(fmt.Sprintf("Exporting %d entries to %s...", n, path))
	})
}

// logFileExt is a file name's extension without the dot.
func logFileExt(name string) string {
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		return name[i+1:]
	}
	return ""
}

// exportText renders the shown entries as the tab-separated file's contents.
func (lv *LogViewer) exportText() string {
	cols := lv.columns()
	var b strings.Builder
	b.WriteString(strings.Join(logHeaders(cols, true), "\t"))
	b.WriteString("\n")
	for _, r := range lv.shown {
		b.WriteString(strings.Join(logCells(cols, r), "\t"))
		b.WriteString("\n")
	}
	return b.String()
}

// showServerLog runs Tools > Server Log: on the selected node's connection.
func (a *App) showServerLog() {
	sc, _ := a.selectedConnTarget()
	if sc == nil {
		a.setStatus(notConnectedMessage)
		return
	}
	a.showLogViewerFor(sc)
}

// showLogViewerFor opens the Server Log viewer on sc: one panel per
// connection, like gossms's showLogViewerFor; asking again raises it.
func (a *App) showLogViewerFor(sc *db.ServerConn) {
	if !a.requireConn(sc) {
		return
	}
	idx := a.panels.FindIndex(func(p layout.Panel) bool {
		lv, ok := p.(*LogViewer)
		return ok && lv.conn == sc
	})
	if idx < 0 {
		lv := NewLogViewer(a, sc)
		idx = a.panels.AddPanel(lv)
		lv.Load()
	}
	a.panels.SetActiveIndex(idx)
	a.focusPanels()
}
