package tui

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/tuikit/controls"
	"github.com/radix29/tuikit/controls/editor"
	"github.com/radix29/tuikit/core"
	"github.com/radix29/tuikit/dialogs"
	"github.com/radix29/tuikit/propsheet"
	"github.com/radix29/tuikit/widgets"
)

// The Connect dialog is gossms's connect_dialog*.go at ebedb8c adapted to
// libpq's fields: Host, Port, Database, User, Password, SSL Mode, Root
// Certificate and Service in place of the server address, the auth-method
// table and the encryption settings. Its Connection String tab is editable:
// text typed there is parsed back into the fields (pgmo.ParseConnectionString)
// when it is left, where gossms's is a read-only preview. The Microsoft Entra
// methods show their own fields and drop History, the string tab and Custom
// Properties.

// Dialog geometry. Every label is padded to connectLabelWidth at construction
// (InputField and DropDown fix their label at New time); the widest,
// "* Token Scope (opt.)", fits without truncation.
//
// connectTwoPaneWidth is also the threshold: a terminal at least that wide
// gets the History pane, a narrower one the right pane alone at
// connectOnePaneWidth (it drops the pane, it does not clip).
const (
	connectLabelWidth = 20
	connectValueWidth = 35
	// A field row is label + gap + "[" + value + "]".
	connectRightWidth  = connectLabelWidth + 1 + connectValueWidth + 2
	connectHistoryPane = 30
	// +2 for the dialog border, +1 for the left margin, +1 for the right.
	connectOnePaneWidth = connectRightWidth + 4
	// border + history pane + rule + gap + right pane + border.
	connectTwoPaneWidth = connectHistoryPane + connectRightWidth + 5
	connectDialogHeight = 24
	connectDialogTitle  = "Connect to Server"
	// connectStringRows is the Connection String row's height: its label and
	// the editor's lines under it.
	connectStringRows = 11

	// The tab's own rows above its fields: tabs, separator, caption.
	connectTabChromeRows = 3
	// Fields the tab keeps in view before Custom Properties, normally
	// connectExtraPropsRows tall, gives up rows (layoutFields).
	connectMinFieldRows   = 3
	connectExtraPropsRows = 3
)

// The right pane's tabs, as tabs indexes them. The Entra methods have the
// first alone.
const (
	connectTabProperties = iota
	connectTabString
	connectTabSSH
)

var connectTabLabels = [...]string{"Connection Properties", "Connection String", "SSH Tunnel"}

// Delete and Profile... act on the History row selected, so they sit at the
// left end under it, away from Connect: Delete destroys a saved connection and
// its password, and a misclick beside Connect cannot be undone.
const (
	connectBtnDelete  widgets.ButtonID = "delete"
	connectBtnProfile widgets.ButtonID = "profile"
	connectBtnNew     widgets.ButtonID = "new"
	connectBtnConnect widgets.ButtonID = "connect"
	connectBtnCancel  widgets.ButtonID = "cancel"
)

// sslModeDefaultLabel is SSL Mode's first row: no sslmode, so libpq's chain
// (the service, PGSSLMODE, then prefer) decides.
const sslModeDefaultLabel = "(default)"

// serviceNoneLabel is Service's first row: no service.
const serviceNoneLabel = "(none)"

// connectAuthMethods are Authentication's rows, top to bottom.
var connectAuthMethods = []config.AuthMethod{config.AuthPassword, config.AuthEntraMFA, config.AuthEntraDeviceCode}

// authMethodLabel is an Authentication row's text.
func authMethodLabel(m config.AuthMethod) string {
	switch m {
	case config.AuthEntraMFA:
		return "Microsoft Entra MFA"
	case config.AuthEntraDeviceCode:
		return "Microsoft Entra Device Code"
	}
	return "PostgreSQL"
}

// connectEntraNote and the TLS notes are the Entra form's guidance under its
// fields.
const (
	connectEntraNote     = "* these fields require proper testing"
	connectEntraTLSNote  = "TLS: verify-full (system trust or Root Certificate)"
	connectFabricTLSNote = "TLS: verify-full; blank scope uses oss-rdbms"
)

// ConnectDialog is the "Connect to Server" modal dialog: a History list on
// the left, and on the right a tabbed pane (the fields, or the connection
// string) over a Custom Properties section both tabs share.
type ConnectDialog struct {
	dialogs.ModalDialog
	app *App

	ddAuth     *widgets.DropDown
	authChoice *widgets.DropDownBinding[config.AuthMethod]
	fTenant    *widgets.InputField
	fClient    *widgets.InputField
	fScope     *widgets.InputField
	// auth is the method the form is laid out for. It follows ddAuth once
	// its list is closed (syncAuthentication): browsing the open list must
	// not rebuild the rows under it.
	auth       config.AuthMethod
	scopeShown bool

	fHost      *widgets.InputField
	fPort      *widgets.InputField
	fDatabase  *widgets.InputField
	fUser      *widgets.InputField
	fPassword  *widgets.InputField
	cbRemember *widgets.CheckBox
	ddSSLMode  *widgets.DropDown
	fRootCert  *widgets.InputField
	ddService  *widgets.DropDown

	// sslChoice and serviceChoice are the values behind ddSSLMode's and
	// ddService's rows ("" for the first, the default / none), plus a saved
	// value the dialog does not offer as a last row (setSSLMode,
	// setService): an sslmode from a hand-edited config.json, a service the
	// service file no longer has. Shown as it is rather than as the default,
	// so Connect dials what was saved and the dial names the problem.
	sslChoice     *widgets.DropDownBinding[pgmo.SSLMode]
	serviceChoice *widgets.DropDownBinding[string]

	// fExtraProps is Custom Properties: runtime parameters as key=value
	// entries (db.ParseExtraProperties).
	fExtraProps *editor.Editor

	// fConnStr is the Connection String tab: the fields as one keyword/value
	// string (db.BuildConnectionString, password masked), editable. connStrBuilt
	// is the text the fields last built; text that differs was typed, and is
	// parsed back into the fields when the editor is left (applyConnStr).
	// connStrErr is why the last parse failed, shown under the editor
	// (connStrHint) until the text parses or is rebuilt.
	fConnStr     *editor.Editor
	connStrBuilt string
	connStrErr   string
	connStrHint  *propsheet.HintRow

	// passwordNote says where a connection without a typed password gets one
	// (db.PasswordSource), under the fields; refreshed with the string.
	// entraNote and tlsNote are the Entra form's.
	passwordNote *propsheet.NoteRow
	entraNote    propsheet.Row
	tlsNote      *propsheet.NoteRow

	// fieldRows wraps each field once: the form's rows change with the
	// method, and a row kept across a rebuild keeps its focus and capture.
	fieldRows map[propsheet.Field]*propsheet.FieldRow
	// properties is the Connection Properties page, connStrPage the
	// Connection String one; tabs hosts them (one page for Entra:
	// entraPages). lastTab is the page shown before a switch, so leaving the
	// string tab can apply it; tabReverting marks the switch back when it
	// does not parse.
	properties   *propsheet.Form
	connStrPage  *propsheet.Form
	tabs         *controls.TabGroup
	entraPages   bool
	lastTab      int
	tabReverting bool

	// The SSH Tunnel page (connect_dialog_ssh.go): its rows, the warning
	// beside SSL Mode, the Connection String page's note, and sshRec, the
	// saved record the draft came from (a History pick or this dialog's
	// first save), nil for a fresh draft; sshPend its drafts whose save is not
	// adopted yet, by record id; unticked the Remember boxes the user
	// unticked, which alone clear a saved secret. sshRowsAuth is the method
	// the rows are laid out for, directSSL the direct entry's SSL Mode a tick
	// set aside.
	sshPage           *propsheet.Form
	cbSSH             *widgets.CheckBox
	fSSHHost          *widgets.InputField
	fSSHPort          *widgets.InputField
	fSSHUser          *widgets.InputField
	ddSSHAuth         *widgets.DropDown
	sshAuthChoice     *widgets.DropDownBinding[config.SSHAuth]
	fKeyFile          *widgets.InputField
	btnKeyFile        *widgets.Button
	keyFileRow        propsheet.Row
	fPassphrase       *widgets.InputField
	cbRememberPhrase  *widgets.CheckBox
	fSSHPassword      *widgets.InputField
	cbRememberSSHPass *widgets.CheckBox
	sshNote           *propsheet.NoteRow
	sshTLSWarn        *propsheet.HintRow
	connStrNote       *propsheet.NoteRow
	sshRec            *config.Connection
	sshPend           map[string]*sshPending
	sshFilled         sshFilled
	reauthBusy        bool         // a Re-authorize, from its trust read to its write's end
	reauthEnded       *atomic.Bool // set for the running Re-authorize write once the dialog stops showing reauthID
	reauthID          string
	unticked          map[*widgets.CheckBox]bool
	sshPrompt         *sshPrompt
	sshRowsAuth       config.SSHAuth
	directSSL         pgmo.SSLMode

	// history is the saved-connection picker; historyConns the connections
	// behind its rows, most recent first (config.Config.MatchByHost("")).
	history      *controls.ListBox
	historyConns []config.Connection

	// Layout, computed by layoutFields and read back by Draw. paneRuleX is
	// the vertical rule's column, or -1 in one-pane mode.
	twoPane          bool
	rightX           int
	paneRuleX        int
	historyHeaderY   int
	extraPropsLabelY int
	layoutRect       core.Rect

	// focusIdx == len(focusable) is the button row, the stop after the last
	// outer scope. The pages' Forms own focus among their fields.
	focusIdx  int
	focusable []focusable

	// connecting is set from Connect until the attempt resolves: every
	// control but Cancel is inert and a spinner runs. Closing connectAttempt
	// stops the spinner's clock and marks the attempt abandoned (a callback
	// whose channel is no longer d.connectAttempt is stale); connectCancel
	// aborts the dial.
	connecting     bool
	connectStarted time.Time
	connectAttempt chan struct{}
	connectCancel  context.CancelFunc
	connectRelease func()
	connectLabel   string

	// target is the query window this showing connects (ShowForQueryPanel,
	// cleared by Hide): Connect dials that window's own connection instead
	// of adding a server; targetThen runs once it is up.
	target     *QueryPanel
	targetThen func()

	gesture core.Gesture[focusable]
}

// NewConnectDialog creates the connection dialog.
func NewConnectDialog(app *App) *ConnectDialog {
	d := &ConnectDialog{app: app}
	d.InitModal(connectDialogTitle, connectOnePaneWidth, connectDialogHeight)

	label := func(s string) string { return core.PadRight(s, connectLabelWidth) }
	d.ddAuth = widgets.NewDropDown(label("Authentication"), nil, connectValueWidth)
	d.authChoice = widgets.BindDropDown(d.ddAuth, connectAuthMethods, authMethodLabel)
	d.fTenant = widgets.NewInputField(label("* Tenant ID (opt.)"), connectValueWidth, false)
	d.fClient = widgets.NewInputField(label("* Client ID (opt.)"), connectValueWidth, false)
	d.fScope = widgets.NewInputField(label("* Token Scope (opt.)"), connectValueWidth, false)
	d.fHost = widgets.NewInputField(label("Host"), connectValueWidth, false)
	d.fPort = widgets.NewInputField(label("Port"), connectValueWidth, false)
	d.fDatabase = widgets.NewInputField(label("Database"), connectValueWidth, false)
	d.fUser = widgets.NewInputField(label("User Name"), connectValueWidth, false)
	d.fPassword = widgets.NewInputField(label("Password"), connectValueWidth, true)
	d.cbRemember = widgets.NewCheckBox("Remember Password")
	d.ddSSLMode = widgets.NewDropDown(label("SSL Mode"), nil, connectValueWidth)
	d.sslChoice = widgets.BindDropDown(d.ddSSLMode, nil, func(m pgmo.SSLMode) string {
		if m == "" {
			return sslModeDefaultLabel
		}
		return string(m)
	})
	d.setSSLMode("")
	d.fRootCert = widgets.NewInputField(label("* Root Certificate"), connectValueWidth, false)
	d.ddService = widgets.NewDropDown(label("Service"), nil, connectValueWidth)
	d.serviceChoice = widgets.BindDropDown(d.ddService, nil, func(name string) string {
		if name == "" {
			return serviceNoneLabel
		}
		return name
	})
	d.setService("")

	d.fExtraProps = editor.NewEditor(nil)
	d.fExtraProps.SetGutterVisible(false)
	d.fExtraProps.SetWrapMode(true)

	d.fConnStr = editor.NewEditor(nil)
	d.fConnStr.SetGutterVisible(false)
	d.fConnStr.SetWrapMode(true)
	d.fConnStr.OnRightClick = d.showConnStrMenu

	d.passwordNote = propsheet.DynamicNote("")
	d.entraNote = propsheet.Note(connectEntraNote)
	d.tlsNote = propsheet.DynamicNote(connectEntraTLSNote)
	d.fieldRows = make(map[propsheet.Field]*propsheet.FieldRow)
	d.properties = propsheet.NewForm()
	d.connStrHint = propsheet.Hint()
	d.initSSHPage(label)
	d.connStrPage = propsheet.NewForm(
		propsheet.NewEditorRow("Connection String (keyword/value or URI):", d.fConnStr, connectStringRows),
		d.connStrHint, d.connStrNote,
	)
	d.tabs = controls.NewTabGroupWithPages(nil, func(i int) { d.tabSelected(i) })
	// Strip, rule, then the page: no header or caption rows (the string page's
	// caption is its editor row's label).
	d.tabs.Layout = controls.TabGroupLayout{}
	d.tabs.Separator = true
	d.tabs.ContentFocusOnly = true
	d.tabs.Navigation = controls.TabNavigation{Paging: true, ConsumeBoundary: true}

	// Browsing the open list notifies too; the form follows once it closes.
	d.authChoice.OnChange = func(config.AuthMethod) { d.syncAuthentication() }
	d.sslChoice.OnChange = func(pgmo.SSLMode) { d.refreshConnStr() }
	d.serviceChoice.OnChange = func(string) { d.refreshConnStr() }
	d.cbRemember.OnChange = func(v bool) {
		d.unticked[d.cbRemember] = !v
		d.refreshConnStr()
	}

	d.history = controls.NewListBox()
	d.history.OnSelect = func(i int) { d.applyHistory(i) }
	d.history.OnActivate = func(i int) {
		d.applyHistory(i)
		d.ButtonGroup().Run(connectBtnConnect)
	}

	d.setButtons()
	d.syncPages()
	d.rebuildRows()
	d.applySize()
	return d
}

// applySize picks two-pane or one-pane width from the terminal size and
// recentres. Called from the constructor, Show and Relayout, so a resize
// across an open dialog switches modes.
func (d *ConnectDialog) applySize() {
	w := connectOnePaneWidth
	if d.app != nil && d.app.screen != nil {
		if sw, _ := d.app.screen.Size(); sw >= connectTwoPaneWidth {
			w = connectTwoPaneWidth
		}
	}
	d.SetSize(w, connectDialogHeight)
	d.layoutFields()
}

// Relayout re-fits the dialog to a resized terminal, re-deciding the pane
// mode first: ModalDialog.Relayout only recentres at the size last asked.
func (d *ConnectDialog) Relayout() { d.applySize() }

// fieldRow is field's one FieldRow.
func (d *ConnectDialog) fieldRow(field propsheet.Field) *propsheet.FieldRow {
	row, ok := d.fieldRows[field]
	if !ok {
		row = propsheet.NewFieldRow(field)
		d.fieldRows[field] = row
	}
	return row
}

// rebuildRows lays the properties page out for the method: Authentication
// (not for a query window's own connection), the method's fields, its notes.
// Unchanged rows are left alone, so a rebuild is no reason to blur an open
// list or end a held press.
func (d *ConnectDialog) rebuildRows() {
	var fields []propsheet.Field
	if d.target == nil {
		fields = append(fields, d.ddAuth)
	}
	var notes []propsheet.Row
	if d.usingEntra() {
		fields = append(fields, d.fHost, d.fPort, d.fDatabase, d.fUser, d.fTenant, d.fClient)
		if d.scopeShown {
			fields = append(fields, d.fScope)
		}
		fields = append(fields, d.fRootCert)
		notes = []propsheet.Row{d.entraNote, d.tlsNote}
	} else {
		fields = append(fields,
			d.fHost, d.fPort, d.fDatabase, d.fUser, d.fPassword, d.cbRemember,
			d.ddSSLMode, d.fRootCert)
		if !d.sshOn() { // a tunnel takes no service
			fields = append(fields, d.ddService)
		}
		notes = []propsheet.Row{d.passwordNote}
	}
	rows := make([]propsheet.Row, 0, len(fields)+len(notes)+1)
	for _, f := range fields {
		rows = append(rows, d.fieldRow(f))
		if f == propsheet.Field(d.ddSSLMode) && d.sshTLSWeak() {
			d.sshTLSWarn.Set(sshTLSWarning)
			rows = append(rows, d.sshTLSWarn)
		}
	}
	rows = append(rows, notes...)
	if slices.Equal(rows, d.properties.Rows()) {
		return
	}
	d.tabs.CancelPageInput(connectTabProperties)
	d.properties.SetRows(rows...)
}

// syncPages gives tabs the method's pages: all three, or Connection
// Properties alone for Entra, which has no connection string or tunnel.
func (d *ConnectDialog) syncPages() {
	entra := d.usingEntra()
	if d.tabs.ActiveIndex() >= 0 && entra == d.entraPages {
		return
	}
	d.entraPages = entra
	pages := []controls.TabPage{{Label: connectTabLabels[0], Content: d.properties}}
	if !entra {
		pages = append(pages, controls.TabPage{Label: connectTabLabels[1], Content: d.connStrPage},
			controls.TabPage{Label: connectTabLabels[2], Content: d.sshPage})
	}
	d.tabs.SetPages(pages)
	d.tabs.SetActiveIndex(connectTabProperties)
	d.lastTab = connectTabProperties
}

// historyStop reports whether History takes focus: only while it shows rows.
// A list with none would still move and activate an unseen selection. Entra
// has no History pane.
func (d *ConnectDialog) historyStop() bool {
	return d.twoPane && !d.usingEntra() && d.history.Bounds().H > 0
}

// rebuildFocusable maintains only the outer stops; TabGroup and the Forms own
// the active page and its fields. A disappearing History stop cannot retain
// focus, and focus stays on the button row if it was there.
func (d *ConnectDialog) rebuildFocusable() {
	onButtons := d.focusable != nil && d.onButtons()
	prev := d.focusedScope()
	var list []focusable
	if d.historyStop() {
		list = append(list, d.history)
	}
	list = append(list, d.tabs)
	if !d.usingEntra() {
		list = append(list, d.fExtraProps)
	}
	d.focusable = list
	if onButtons {
		// A resize switching the pane mode is no reason to leave the buttons.
		d.setFocus(len(list))
		return
	}
	d.setFocus(max(dialogs.IndexOfFocusable(list, prev), 0))
}

// onButtons reports whether the button row has focus.
func (d *ConnectDialog) onButtons() bool { return d.focusIdx == len(d.focusable) }

// focusedScope is the outer stop that has focus, or nil on the button row.
func (d *ConnectDialog) focusedScope() focusable {
	if d.focusIdx < 0 || d.focusIdx >= len(d.focusable) {
		return nil
	}
	return d.focusable[d.focusIdx]
}

// focusedWidget resolves the pages' inner focus without keeping a second
// field index: the field, or the Connection String editor.
func (d *ConnectDialog) focusedWidget() focusable {
	w := d.focusedScope()
	if w != d.tabs {
		return w
	}
	form, ok := d.tabs.ActiveContent().(*propsheet.Form)
	if !ok {
		return nil
	}
	switch row := form.FocusedRow().(type) {
	case *propsheet.FieldRow:
		return row.Field
	case *propsheet.EditorRow:
		return row.Editor()
	}
	return nil
}

// focusWidget moves focus onto w, wherever it sits: an outer stop, a field
// on the properties page, or the Connection String editor.
func (d *ConnectDialog) focusWidget(w focusable) {
	if field, ok := w.(propsheet.Field); ok {
		if row, ok := d.fieldRows[field]; ok && slices.Contains(d.properties.Rows(), propsheet.Row(row)) {
			d.setTab(connectTabProperties)
			d.properties.FocusField(field)
			d.setFocus(dialogs.IndexOfFocusable(d.focusable, d.tabs))
			return
		}
	}
	if w == focusable(d.fConnStr) {
		d.setTab(connectTabString)
		d.connStrPage.FocusFirst()
		w = d.tabs
	}
	if i := dialogs.IndexOfFocusable(d.focusable, w); i >= 0 {
		d.setFocus(i)
	}
}

// tab is the page showing.
func (d *ConnectDialog) tab() int { return d.tabs.ActiveIndex() }

// setTab switches the right pane (tabSelected checks the switch).
func (d *ConnectDialog) setTab(t int) {
	if d.usingEntra() && t != connectTabProperties {
		d.app.setStatus(entraUnsupportedMessage)
		return
	}
	d.tabs.SetActiveIndex(t)
}

// tabSelected follows a page switch, by key, click or setTab. Leaving the
// Connection String tab applies text typed there; a string that does not
// parse switches back, with the reason under it.
func (d *ConnectDialog) tabSelected(i int) {
	if d.tabReverting {
		return
	}
	if d.lastTab == connectTabString && i != connectTabString && !d.applyConnStr() {
		d.tabReverting = true
		d.tabs.SetActiveIndex(connectTabString)
		d.tabReverting = false
		return
	}
	d.lastTab = i
	d.refreshConnStr()
}

// moveFocus steps the ring by dir, past any disabled entry, entering a page
// at its near end. Leaving the button row resets it to Connect, the button
// Enter presses from a field.
func (d *ConnectDialog) moveFocus(dir int) {
	d.setFocus(dialogs.RingStep(d.focusable, d.focusIdx, dir))
	if d.focusedScope() == d.tabs {
		if form, ok := d.tabs.ActiveContent().(*propsheet.Form); ok {
			if dir < 0 {
				form.FocusLast()
			} else {
				form.FocusFirst()
			}
		}
	}
	if !d.onButtons() {
		d.ButtonGroup().SetFocusedID(connectBtnConnect)
	}
}

// setFocus focuses focusable[i], or the button row at len(focusable).
func (d *ConnectDialog) setFocus(i int) {
	before := d.focusedWidget()
	d.focusIdx = dialogs.SetFocusIn(d.focusable, i, i)
	d.focusChanged(before)
}

// focusChanged follows a focus move from before: leaving the Connection
// String editor applies what was typed there, and the string is refreshed —
// once a field is left, not per keystroke.
func (d *ConnectDialog) focusChanged(before focusable) {
	if before == focusable(d.fConnStr) && d.focusedWidget() != focusable(d.fConnStr) {
		d.applyConnStr()
	}
	d.refreshConnStr()
}

// setSSLMode selects mode in SSL Mode ("" is the default row); a mode the
// dialog does not offer is shown on a last row of its own.
func (d *ConnectDialog) setSSLMode(mode pgmo.SSLMode) {
	modes := []pgmo.SSLMode{
		"", pgmo.SSLModeDisable, pgmo.SSLModeAllow, pgmo.SSLModePrefer,
		pgmo.SSLModeRequire, pgmo.SSLModeVerifyCA, pgmo.SSLModeVerifyFull,
	}
	if !slices.Contains(modes, mode) {
		modes = append(modes, mode)
	}
	d.sslChoice.SetValues(modes)
	d.sslChoice.Select(mode)
}

// setService selects name in Service ("" is none), listing the service
// file's entries (config.ServiceNames, read on each call so an edit to the
// file shows at the next Show); a name the file lacks is shown on a last row
// of its own. A file that cannot be read lists nothing and says so on the
// status bar.
func (d *ConnectDialog) setService(name string) {
	var names []string
	var err error
	if !d.sshOn() { // an SSH draft reads no service file before its submit
		names, err = config.ServiceNames()
	}
	if err != nil && d.app != nil {
		d.app.setStatus(fmt.Sprintf("Service file %s: %v", config.ServiceFile(), err))
	}
	values := append([]string{""}, names...)
	if !slices.Contains(values, name) {
		values = append(values, name)
	}
	d.serviceChoice.SetValues(values)
	d.serviceChoice.Select(name)
}

// sslMode and service are the selected rows' values.
func (d *ConnectDialog) sslMode() pgmo.SSLMode {
	mode, _ := d.sslChoice.Selected()
	return mode
}
func (d *ConnectDialog) service() string {
	name, _ := d.serviceChoice.Selected()
	return name
}

// PreFill fills the form from a saved connection (the History pane's path).
// Remember Password is ticked for an entry carrying a password (or an
// unreadable one), so it stays remembered until deliberately unticked.
func (d *ConnectDialog) PreFill(c *config.Connection) {
	d.setAuthentication(c.AuthMethod)
	d.preFillSSH(c)
	d.fHost.SetValue(c.Host)
	d.fPort.SetValue("")
	if c.Port != 0 {
		d.fPort.SetValue(strconv.Itoa(c.Port))
	}
	d.fDatabase.SetValue(c.Database)
	d.fUser.SetValue(c.User)
	d.fPassword.SetValue(c.Password)
	d.cbRemember.SetChecked(c.RememberPassword || c.Password != "" || c.PasswordUnreadable())
	d.tickSSHKept()
	d.setSSLMode(c.SSLMode)
	d.fRootCert.SetValue(c.SSLRootCert)
	d.setService(c.Service)
	d.rebuildRows()
	d.fExtraProps.SetText(c.ExtraProperties)
	if d.usingEntra() {
		d.fPassword.SetValue("")
		d.cbRemember.SetChecked(false)
	}
	// Picked, not typed: the head of a long value is what identifies it, and
	// SetValue alone leaves the view on the tail.
	for _, f := range d.inputFields() {
		f.ShowFromStart()
	}
	// The pick replaces whatever was typed into the string too.
	d.setConnStrErr("")
	d.connStrBuilt = d.fConnStr.Text()
	d.refreshConnStr()
}

// inputFields is the properties tab's text fields, in drawing order.
func (d *ConnectDialog) inputFields() []*widgets.InputField {
	if d.usingEntra() {
		fields := []*widgets.InputField{d.fHost, d.fPort, d.fDatabase, d.fUser, d.fTenant, d.fClient}
		if d.fabricDraft() {
			fields = append(fields, d.fScope)
		}
		return append(fields, d.fRootCert)
	}
	return []*widgets.InputField{d.fHost, d.fPort, d.fDatabase, d.fUser, d.fPassword, d.fRootCert}
}

func (d *ConnectDialog) usingEntra() bool { return d.auth != config.AuthPassword }

func (d *ConnectDialog) fabricDraft() bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(d.fHost.Value())), ".horizondb.fabric.microsoft.com")
}

// syncAuthentication lays the form out for ddAuth's method once its list is
// closed.
func (d *ConnectDialog) syncAuthentication() {
	if d.ddAuth.OverlayActive() {
		return
	}
	if method, ok := d.authChoice.Selected(); ok && method != d.auth {
		d.setAuthentication(method)
	}
}

// setAuthentication switches the form to method. A query window's own
// connection is ordinary authentication only. Leaving or entering Entra
// clears the password and the SSH secrets, which an Entra sign-in never takes.
func (d *ConnectDialog) setAuthentication(method config.AuthMethod) {
	if d.target != nil && method != config.AuthPassword {
		method = config.AuthPassword
		d.app.setStatus(entraUnsupportedMessage)
	}
	if d.auth != method && (d.usingEntra() || method != config.AuthPassword) {
		d.fPassword.SetValue("")
		d.cbRemember.SetChecked(false)
		d.clearSSHSecrets("")
	}
	d.auth = method
	d.authChoice.Select(method)
	if d.usingEntra() {
		d.connStrBuilt = ""
		d.setConnStrErr("")
		d.fConnStr.SetText("")
	}
	d.syncRows()
}

// syncRows brings the pages, rows and outer ring in line with the method
// and, for Entra, whether the host is Fabric's (the Token Scope row).
func (d *ConnectDialog) syncRows() {
	d.scopeShown = d.usingEntra() && d.fabricDraft()
	d.tlsNote.SetText(connectEntraTLSNote)
	if d.scopeShown {
		d.tlsNote.SetText(connectFabricTLSNote)
	}
	d.syncPages()
	d.rebuildRows()
	d.rebuildFocusable()
}

// resetForm clears the right pane to its built state, focus on Host. History
// is left alone.
func (d *ConnectDialog) resetForm() {
	d.setAuthentication(config.AuthPassword)
	d.preFillSSH(&config.Connection{})
	for _, f := range d.inputFields() {
		f.SetValue("")
	}
	d.fTenant.SetValue("")
	d.fClient.SetValue("")
	d.fScope.SetValue("")
	d.fExtraProps.SetText("")
	d.cbRemember.SetChecked(false)
	d.setSSLMode("")
	d.setService("")
	d.setConnStrErr("")
	d.fConnStr.SetText("")
	d.connStrBuilt = "" // not typed: refreshConnStr rebuilds it
	d.setTab(connectTabProperties)
	d.ButtonGroup().SetFocusedID(connectBtnConnect)
	d.focusWidget(d.fHost)
	d.refreshConnStr()
}

// formEmpty reports whether nothing identifying a server is filled in: Show
// pre-fills the latest connection only into such a form, so half-typed
// fields survive a Hide.
func (d *ConnectDialog) formEmpty() bool {
	return strings.TrimSpace(d.fHost.Value()) == "" && d.service() == "" &&
		strings.TrimSpace(d.fDatabase.Value()) == "" && strings.TrimSpace(d.fUser.Value()) == ""
}

// Show opens the dialog: re-decides the pane mode, refills History (a
// connection made since is a new row) and the service list.
func (d *ConnectDialog) Show() {
	d.applySize()
	d.ModalDialog.Show()
	// A latch must not survive into the next showing (it would route every
	// click to that field).
	d.cancelInput()
	d.gesture.Release()
	d.tabs.CancelMouseDrag()
	// Back onto Connect: an attempt moves focus to Cancel, and one that
	// succeeded or was cancelled closed the dialog with it still there, so
	// Enter would close instead of connecting.
	d.ButtonGroup().SetFocusedID(connectBtnConnect)
	if !d.usingEntra() && !d.sshOn() {
		d.setService(d.service())
	}
	d.reloadHistory()
	// Open on the most recent connection (as SSMS does), but only into an
	// empty form.
	if len(d.historyConns) > 0 && d.formEmpty() {
		d.history.SetSelected(0)
		d.applyHistory(0)
	} else {
		d.syncHistorySelection()
	}
	d.syncRows()
	// On History when it has a row to pick; an empty one would only swallow
	// the Enter meant for Connect.
	if len(d.historyConns) > 0 && d.historyStop() {
		d.setFocus(0)
	} else {
		d.focusWidget(d.fHost)
	}
}

// ShowForQueryPanel opens the dialog to connect qp (an Execute in a window
// with no connection), then runs then (nil for nothing) on success. A window
// that had a connection pre-fills it, in its database.
func (d *ConnectDialog) ShowForQueryPanel(qp *QueryPanel, then func()) {
	if qp.conn != nil && qp.conn.IsEntra() || qp.connectSource != nil && qp.connectSource.IsEntra() {
		d.app.setStatus(entraUnsupportedMessage)
		return
	}
	d.setAuthentication(config.AuthPassword)
	d.target, d.targetThen = qp, then
	if qp.conn != nil {
		opts := qp.conn.Opts
		if qp.database != "" {
			opts.Database = qp.database
		}
		d.PreFill(&opts)
	}
	d.Show()
	// Onto the form, not History: Enter there re-fills from the highlighted
	// row, which carries no database.
	if qp.conn != nil {
		d.focusWidget(d.fHost)
	}
}

// port reads the Port field: 0 when empty (the service, PGPORT or 5432
// decide), an error for anything but a number from 1 to 65535 — not a
// silent 5432, which would look like the typo worked.
func (d *ConnectDialog) port() (int, error) {
	s := strings.TrimSpace(d.fPort.Value())
	if s == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 {
		if d.usingEntra() {
			return 0, fmt.Errorf("port must be a number from 1 to 65535")
		}
		return 0, fmt.Errorf("the port %q must be a number from 1 to 65535", s)
	}
	return n, nil
}

// currentOptions assembles a config.Connection from the fields, and the
// Port field's error if it holds no port (the connection then has none).
// Name is left zero; config.Config.AddOrUpdate fills it once a connection
// succeeds.
func (d *ConnectDialog) currentOptions() (config.Connection, error) {
	port, err := d.port()
	if d.usingEntra() {
		return config.Connection{
			AuthMethod: d.auth, Host: strings.TrimSpace(d.fHost.Value()), Port: port,
			Database: d.fDatabase.Value(), User: d.fUser.Value(),
			SSLMode: pgmo.SSLModeVerifyFull, SSLRootCert: strings.TrimSpace(d.fRootCert.Value()),
		}, err
	}
	opts := config.Connection{
		Host:             strings.TrimSpace(d.fHost.Value()),
		Port:             port,
		Database:         d.fDatabase.Value(),
		User:             d.fUser.Value(),
		Password:         d.fPassword.Value(),
		RememberPassword: d.cbRemember.Checked(),
		Service:          d.service(),
		SSLMode:          d.sslMode(),
		SSLRootCert:      strings.TrimSpace(d.fRootCert.Value()),
		ExtraProperties:  strings.TrimSpace(d.fExtraProps.Text()),
	}
	if d.sshOn() {
		err = cmp.Or(err, d.sshOptions(&opts))
	}
	return opts, err
}

// Hide leaves the connecting state so a dismissed dialog does not reopen
// with a spinner running, and retires held input.
func (d *ConnectDialog) Hide() {
	d.cancelInput()
	d.tabs.Focus(false)
	d.fExtraProps.Focus(false)
	d.stopConnecting()
	d.target, d.targetThen = nil, nil
	d.rebuildRows()
	d.ModalDialog.Hide()
	d.endReauthOwner("")
}

// FocusClipboardTargetAt implements core.ClipboardFocuser: a right-click on
// a field of the properties page or on Custom Properties focuses it for the
// app's Cut/Copy/Paste menu. The Connection String editor has its own menu
// (showConnStrMenu); nothing is taken under an open list or mid-connect,
// when only Cancel answers.
func (d *ConnectDialog) FocusClipboardTargetAt(x, y int) bool {
	if d.connecting || d.tabs.OverlayActive() {
		return false
	}
	if d.tabs.ActiveContent() == d.properties && d.properties.FocusCopyableAt(x, y) {
		d.setFocus(dialogs.IndexOfFocusable(d.focusable, d.tabs))
		return true
	}
	i := dialogs.ClipboardFieldAt(d.focusable, x, y)
	if i < 0 {
		return false
	}
	d.setFocus(i)
	return true
}

// FocusedClipboardTarget implements core.ClipboardHost: whichever text field
// or editor has focus. A dropdown, checkbox, list or button answers nil.
func (d *ConnectDialog) FocusedClipboardTarget() core.ClipboardTarget {
	if d.connecting {
		return nil
	}
	if d.focusedScope() == d.tabs {
		return d.tabs.FocusedClipboardTarget()
	}
	return dialogs.FocusedClipboardTarget(d.focusable, d.focusIdx)
}
