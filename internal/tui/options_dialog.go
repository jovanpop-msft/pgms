package tui

import (
	"strconv"
	"strings"

	"github.com/gdamore/tcell/v3"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/tuikit/controls/editor"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/propsheet"
	"github.com/radix29/tuikit/theme"
	"github.com/radix29/tuikit/widgets"
)

// OptionsDialog is the application's Options/Settings dialog, reachable
// from Tools > Options. gossms's, without its SQL Format Style (pgms has one
// SQL style, docs/decisions.md § Saved connections) and Extended Events
// capacity (no counterpart), with a Client Tools section of pgMS's own: the
// directory pg_dump, pg_restore and pg_dumpall are run from (P13.1).
type OptionsDialog struct {
	*propsheet.FormDialog
	app *App

	ddTheme        *widgets.DropDown
	ddTreeStyle    *widgets.DropDown // config.AllTreeStyles, in that order; ddTheme's theme's
	ddIconStyle    *widgets.DropDown // config.AllIconStyles, in that order
	fMaxCellLen    *widgets.InputField
	fMaxTextLen    *widgets.InputField
	fIndentWidth   *widgets.InputField
	fMaxFetchRows  *widgets.InputField
	cbIntelliSense *widgets.CheckBox
	cbUnknown      *widgets.CheckBox
	cbNeutralize   *widgets.CheckBox
	fToolsDir      *widgets.InputField // config.ClientToolsDir

	// treeStyles is each theme's tree style as edited so far: ddTreeStyle shows
	// the one for ddTheme's selection, and apply saves them all. Show fills it
	// from the config.
	treeStyles map[config.ColorTheme]config.TreeStyle
}

// NewOptionsDialog creates the Options dialog.
func NewOptionsDialog(app *App) *OptionsDialog {
	d := &OptionsDialog{app: app}

	themes := config.AllColorThemes()
	themeLabels := slicex.Map(themes, config.ColorThemeName)
	d.ddTheme = widgets.NewDropDown(optionsLabel("Color theme:"), themeLabels, optionsDropDownWidth)
	d.ddTheme.OnChange = func(int) { d.showTreeStyle() }

	treeStyles := config.AllTreeStyles()
	treeLabels := slicex.Map(treeStyles, config.TreeStyleName)
	d.ddTreeStyle = widgets.NewDropDown(optionsLabel("Tree style:"), treeLabels, optionsDropDownWidth)
	d.ddTreeStyle.OnChange = func(i int) {
		if t, ok := d.selectedTheme(); ok && i >= 0 && i < len(treeStyles) {
			d.treeStyles[t] = treeStyles[i]
		}
	}

	styles := config.AllIconStyles()
	iconLabels := slicex.Map(styles, config.IconStyleName)
	d.ddIconStyle = widgets.NewDropDown(optionsLabel("Object Explorer icons:"), iconLabels, optionsDropDownWidth)

	d.fIndentWidth = widgets.NewInputField(optionsLabel("Indent size (spaces):"), optionsFieldWidth, false)
	d.cbIntelliSense = widgets.NewCheckBox("Enable IntelliSense (autocomplete)")
	d.cbUnknown = widgets.NewCheckBox("Underline unknown table names")
	d.fMaxCellLen = widgets.NewInputField(optionsLabel("Max default cell length:"), optionsFieldWidth, false)
	d.fMaxTextLen = widgets.NewInputField(optionsLabel("Max characters per column (text):"), optionsFieldWidth, false)
	d.fMaxFetchRows = widgets.NewInputField(optionsLabel("Max fetch rows (0 = unlimited):"), optionsFieldWidth, false)
	d.cbNeutralize = widgets.NewCheckBox("Neutralize spreadsheet formulas on export")
	d.fToolsDir = widgets.NewInputField(optionsLabel("Directory (empty = PATH):"), optionsPathWidth, false)
	// Every field is a non-negative whole number: digits only, which also sets
	// them against the right bracket.
	for _, f := range []*widgets.InputField{d.fIndentWidth, d.fMaxCellLen, d.fMaxTextLen, d.fMaxFetchRows} {
		f.SetInputKind(widgets.InputDigits)
	}
	form := propsheet.NewForm()
	for _, section := range []struct {
		title  string
		fields []propsheet.Field
	}{
		{"Appearance", []propsheet.Field{d.ddTheme, d.ddTreeStyle, d.ddIconStyle}},
		{"Query Editor", []propsheet.Field{d.fIndentWidth, d.cbIntelliSense, d.cbUnknown}},
		{"Results", []propsheet.Field{d.fMaxCellLen, d.fMaxTextLen, d.fMaxFetchRows, d.cbNeutralize}},
		{"Client Tools (pg_dump, pg_restore, pg_dumpall)", []propsheet.Field{d.fToolsDir}},
	} {
		form.Add(propsheet.Section(section.title))
		for _, field := range section.fields {
			form.Add(propsheet.NewFieldRow(field))
		}
	}
	d.FormDialog = propsheet.NewFormDialog("Options", optionsWidth, optionsHeight, form, optionsButtons)
	d.InitialButton = 0
	d.PaddingX, d.PaddingTop = 3, 0
	d.OnButton = d.doButton
	return d
}

// Show opens the dialog with OK focused, pre-filling every
// control from the current config.
func (d *OptionsDialog) Show() {
	for i, st := range config.AllIconStyles() {
		if st == d.app.cfg.IconStyle {
			d.ddIconStyle.SetSelected(i)
			break
		}
	}
	for i, t := range config.AllColorThemes() {
		if t == d.app.cfg.Theme {
			d.ddTheme.SetSelected(i)
			break
		}
	}
	d.treeStyles = make(map[config.ColorTheme]config.TreeStyle)
	for _, t := range config.AllColorThemes() {
		d.treeStyles[t] = d.app.cfg.TreeStyleFor(t)
	}
	d.showTreeStyle()
	d.fMaxCellLen.SetValue(strconv.Itoa(d.app.cfg.MaxCellLength))
	d.fMaxTextLen.SetValue(strconv.Itoa(d.app.cfg.MaxTextColumnLength))
	d.fIndentWidth.SetValue(strconv.Itoa(d.app.cfg.IndentWidth))
	d.fMaxFetchRows.SetValue(strconv.Itoa(max(d.app.cfg.MaxFetchRows, 0)))
	d.cbIntelliSense.SetChecked(!d.app.cfg.IntelliSenseDisabled)
	d.cbUnknown.SetChecked(d.app.cfg.MarkUnknownTables)
	d.cbNeutralize.SetChecked(!d.app.cfg.ExportKeepFormulas)
	d.fToolsDir.SetValue(d.app.cfg.ClientToolsDir)
	d.FormDialog.Show()
}

// selectedTheme is ddTheme's selection.
func (d *OptionsDialog) selectedTheme() (config.ColorTheme, bool) {
	themes := config.AllColorThemes()
	if i := d.ddTheme.Selected(); i >= 0 && i < len(themes) {
		return themes[i], true
	}
	return 0, false
}

// showTreeStyle points ddTreeStyle at the selected theme's tree style.
func (d *OptionsDialog) showTreeStyle() {
	t, ok := d.selectedTheme()
	if !ok {
		return
	}
	cur := d.treeStyles[t]
	for i, ts := range config.AllTreeStyles() {
		if ts == cur {
			d.ddTreeStyle.SetSelected(i)
			return
		}
	}
}

// The Options dialog's geometry. Every labelled control pads its label to
// optionsLabelWidth, so the input boxes and dropdowns line up in one column.
const (
	optionsWidth         = 60
	optionsHeight        = 24
	optionsLabelWidth    = 33 // "Max characters per column (text):", the longest
	optionsDropDownWidth = 16
	optionsFieldWidth    = 9
	// optionsPathWidth ends the path field where the dropdowns end; a longer
	// path scrolls.
	optionsPathWidth = optionsDropDownWidth
)

// optionsLabel pads a control label to the shared label column.
func optionsLabel(s string) string {
	return s + strings.Repeat(" ", max(optionsLabelWidth-core.DisplayWidth(s), 0))
}

// optionsButtons is the button row, drawn and hit-tested alike.
var optionsButtons = []string{"OK", "Cancel"}

func (d *OptionsDialog) doButton(btn int) {
	switch btn {
	case 0: // OK
		d.apply()
		d.Hide()
	case 1: // Cancel
		d.Hide()
	}
}

// editorIndentHost is a dialog holding Editors that Options' indent size has to
// reach while open: every propsheet.PropertySheet-based dialog, by promotion.
// Matched structurally rather than by naming the concrete dialogs, since which
// sheets host a writable EditorRow changes with the pages.
type editorIndentHost interface{ SetEditorIndentWidth(n int) }

// apply commits every setting to the config and persists it. The theme needs
// only the palette swapped: every style is read from it at draw time. The
// icon style is read by Object Explorer's rows, rebuilt here so the change
// shows at once; so is each theme's tree style, which the rebuild switches
// once the theme is set.
//
// The indent size needs one step the others don't: the rest are read from
// cfg where used, but the width lives in each Editor, so it is pushed into
// the open property sheets and query panels (and the default new editors
// are seeded from) here.
func (d *OptionsDialog) apply() {
	styles := config.AllIconStyles()
	if i := d.ddIconStyle.Selected(); i >= 0 && i < len(styles) {
		d.app.cfg.IconStyle = styles[i]
	}
	if t, ok := d.selectedTheme(); ok {
		d.app.cfg.Theme = t
		applyColorTheme(d.app.screen, d.app.cfg.Theme)
	}
	for t, ts := range d.treeStyles {
		d.app.cfg.SetTreeStyle(t, ts)
	}
	d.app.explorer.rebuild()
	if n, err := strconv.Atoi(d.fMaxCellLen.Value()); err == nil && n > 0 {
		d.app.cfg.MaxCellLength = n
	} else {
		d.app.cfg.MaxCellLength = config.DefaultMaxCellLength
	}
	if n, err := strconv.Atoi(d.fMaxTextLen.Value()); err == nil && n > 0 {
		d.app.cfg.MaxTextColumnLength = n
	} else {
		d.app.cfg.MaxTextColumnLength = config.DefaultMaxTextColumnLength
	}
	n := config.DefaultIndentWidth
	if v, err := strconv.Atoi(d.fIndentWidth.Value()); err == nil && v >= 1 && v <= config.MaxIndentWidth {
		n = v
	}
	d.app.cfg.IndentWidth = n
	editor.SetDefaultIndentWidth(n)
	for _, dlg := range d.app.modals.Registered() {
		if h, ok := dlg.(editorIndentHost); ok {
			h.SetEditorIndentWidth(n)
		}
	}
	for i := range d.app.panels.Count() {
		if qp, ok := d.app.panels.PanelAt(i).(*QueryPanel); ok {
			qp.editor.SetIndentWidth(n)
		}
	}
	// A run reads it when it starts; one in flight keeps its cap. Anything but a
	// positive number (0, negative, not a number) is the default, unlimited.
	if n, err := strconv.Atoi(d.fMaxFetchRows.Value()); err == nil && n > 0 {
		d.app.cfg.MaxFetchRows = n
	} else {
		d.app.cfg.MaxFetchRows = 0
	}
	d.app.cfg.IntelliSenseDisabled = !d.cbIntelliSense.Checked()
	d.app.cfg.MarkUnknownTables = d.cbUnknown.Checked()
	// Read when an export or a Results To File run starts.
	d.app.cfg.ExportKeepFormulas = !d.cbNeutralize.Checked()
	// Read when a dialog looks for a tool (dump.Find).
	d.app.cfg.ClientToolsDir = strings.TrimSpace(d.fToolsDir.Value())
	d.app.saveConfig(func(err error) {
		if err != nil {
			d.app.logStatus("save config: %v", err)
		}
	})
}

// applyColorTheme makes t's palette the active one, and s's default style its
// ground: a cell drawn without a background (a chart canvas's gaps) takes the
// screen style, which core.Init set from whatever palette was active then. The
// Sync repaints every cell: tcell resolves the screen style only when it emits a
// cell, and one whose content and style are unchanged is never re-emitted, so it
// would keep the old ground. s may be nil (an App a test builds).
func applyColorTheme(s tcell.Screen, t config.ColorTheme) {
	switch t {
	case config.ThemeLight:
		theme.SetPalette(theme.Light)
	case config.ThemeClassic:
		theme.SetPalette(theme.Classic)
	case config.ThemeMC:
		theme.SetPalette(theme.MC)
	case config.ThemeMCRetro:
		theme.SetPalette(theme.MCRetro)
	case config.ThemeNorton:
		theme.SetPalette(theme.Norton)
	default:
		theme.SetPalette(theme.Default)
	}
	if s != nil {
		s.SetStyle(theme.StyleDefault())
		s.Sync()
	}
}
