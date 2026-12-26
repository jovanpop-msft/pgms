package tui

import (
	"strconv"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/tuikit/core"
)

// applyHistory fills the form from History row i.
func (d *ConnectDialog) applyHistory(i int) {
	if d.usingEntra() {
		return
	}
	if i < 0 || i >= len(d.historyConns) {
		return
	}
	d.PreFill(&d.historyConns[i])
}

// syncHistorySelection moves the History highlight onto the row the form is
// showing, matched on the saved-connection key; a form matching nothing
// saved leaves it.
func (d *ConnectDialog) syncHistorySelection() {
	if d.usingEntra() {
		return
	}
	opts, _ := d.currentOptions()
	name := opts.GeneratedName()
	for i, c := range d.historyConns {
		if c.SSH != nil && opts.SSH != nil && c.RecordID != "" && c.RecordID == opts.RecordID ||
			c.SSH == nil && opts.SSH == nil && c.GeneratedName() == name {
			d.history.SetSelected(i)
			return
		}
	}
}

// deleteSelectedHistory removes the highlighted saved connection after a
// confirmation naming it: it carries the sealed password, which retyping
// does not recover. The confirmation is a nested dialog, leaving this one
// inert, so the selection cannot move under the callback.
func (d *ConnectDialog) deleteSelectedHistory() {
	if d.usingEntra() {
		d.app.setStatus(entraUnsupportedMessage)
		return
	}
	i := d.history.Selected()
	if i < 0 || i >= len(d.historyConns) || d.app == nil || d.app.cfg == nil {
		return
	}
	name, conn := d.historyConns[i].GeneratedName(), d.historyConns[i]
	d.app.confirmDialog().ShowConfirmDefaultNo("Delete Connection",
		"Remove "+connectionLabel(d.historyConns[i], 0)+" from the saved connections? Any password saved with it is deleted too.",
		func(confirmed bool) {
			if !confirmed || conn.SSH == nil && !d.app.cfg.RemoveConnection(name) {
				return
			}
			// An SSH profile by its record, never by a name it may share.
			if conn.SSH != nil && !d.app.cfg.DeleteSSHEntry(conn) {
				d.app.setStatus("Not deleted: " + connectionLabel(conn, 0) + " is gone or changed")
				return
			}
			d.refreshConnectionTitles()
			d.app.saveConfig(func(err error) {
				if err != nil {
					d.app.alertDialog().ShowAlert("Delete Connection",
						"Removed, but the configuration could not be saved: "+err.Error())
				}
			})
			d.reloadHistory()
			if len(d.historyConns) == 0 {
				d.resetForm()
				return
			}
			// Onto the row that took the deleted one's place, so highlight and
			// form agree.
			next := min(i, len(d.historyConns)-1)
			d.history.SetSelected(next)
			d.applyHistory(next)
		})
}

// profileSelectedHistory opens the Profile dialog on the highlighted saved
// connection (config.Config.SetProfile). The highlight stays on the same
// entry, which reloadHistory may renumber.
func (d *ConnectDialog) profileSelectedHistory() {
	if d.usingEntra() {
		d.app.setStatus(entraUnsupportedMessage)
		return
	}
	i := d.history.Selected()
	if i < 0 || i >= len(d.historyConns) || d.app == nil || d.app.cfg == nil {
		return
	}
	conn := d.historyConns[i]
	key := conn.GeneratedName()
	d.app.profileDialog().ShowProfile(conn, func(name string, allow config.AllowClass) error {
		set := func() error { return d.app.cfg.SetProfile(key, name, allow) }
		if conn.SSH != nil {
			set = func() error { return d.app.cfg.SetSSHProfile(conn.RecordID, name, allow) }
		}
		if err := set(); err != nil {
			return err
		}
		d.app.saveConfig(func(err error) {
			if err != nil {
				d.app.alertDialog().ShowAlert("Connection Profile",
					"Named, but the configuration could not be saved: "+err.Error())
			}
		})
		d.reloadHistory()
		d.refreshConnectionTitles()
		for j, c := range d.historyConns {
			if c.SSH != nil && c.RecordID == conn.RecordID || c.SSH == nil && conn.SSH == nil && c.GeneratedName() == key {
				d.history.SetSelected(j)
				break
			}
		}
		return nil
	})
}

// refreshConnectionTitles repaints what names a connection by its profile: the
// Object Explorer roots and the shown Details caption, without reloading either
// (gossms 4cbf700).
func (d *ConnectDialog) refreshConnectionTitles() {
	d.app.explorer.rebuild()
	if db := d.app.detailBrowser; db != nil {
		db.Retitle(d.app, db.currentNode)
	}
}

// reloadHistory refills the History pane from the saved connections, most
// recent first.
func (d *ConnectDialog) reloadHistory() {
	d.historyConns = nil
	if d.app != nil && d.app.cfg != nil {
		d.historyConns = d.app.cfg.MatchByHost("")
	}
	items := slicex.Map(d.historyConns, matchLabel)
	d.history.SetItems(items)
}

// History row label budget: the ListBox's selection marker ("▸ ") and, once
// the list overflows, its scrollbar column are reserved, or the end of the
// label — the user, what tells two entries for one host apart — is cut.
const (
	historyMarkerWidth    = 2
	historyScrollbarWidth = 1
	historyLabelWidth     = connectHistoryPane - historyMarkerWidth - historyScrollbarWidth
)

// Floors a long host or database is clipped no shorter than (ellipsis
// included), and the budget for a profile name.
const (
	matchHostFloor     = 6
	matchDatabaseFloor = 6
	matchProfileWidth  = 10
)

// matchLabel is a saved connection's History row: "host:port/database
// user", a service connection's "service pg18" form when it names no host,
// fitted to historyLabelWidth. The port and user are never clipped; a long
// database gives up room first, down to matchDatabaseFloor, then the host,
// down to matchHostFloor. A named connection leads with its profile name in
// brackets. Display only: the stored Name stays whole.
func matchLabel(c config.Connection) string {
	return connectionLabel(c, historyLabelWidth)
}

// connectionLabel is matchLabel fitted to width columns; width 0 is whole,
// for a message naming the connection.
func connectionLabel(c config.Connection, width int) string {
	prefix := ""
	if c.Profile != "" {
		prefix = "[" + core.Truncate(c.Profile, matchProfileWidth) + "] "
	}
	host := c.Host
	if host == "" && c.Service != "" {
		host = "service " + c.Service
	}
	port := ""
	if c.Port != 0 && c.Port != config.DefaultPort {
		port = ":" + strconv.Itoa(c.Port)
	}
	db := c.Database
	user := ""
	if c.User != "" {
		user = " " + c.User
	}
	join := func(h, d string) string {
		s := prefix + h + port
		if d != "" {
			s += "/" + d
		}
		return s + user
	}
	if width <= 0 || core.DisplayWidth(join(host, db)) <= width {
		return join(host, db)
	}
	fixed := core.DisplayWidth(join("", ""))
	if db != "" {
		fixed++ // the "/"
	}
	avail := width - fixed
	hw, dw := core.DisplayWidth(host), core.DisplayWidth(db)
	dw = min(dw, max(matchDatabaseFloor, avail-hw))
	hw = min(hw, max(matchHostFloor, avail-dw))
	// The floors are preferences: past them the database, then the host,
	// gives up more rather than the user being cut off the end.
	if over := hw + dw - avail; over > 0 {
		cut := min(over, max(0, dw-1))
		dw -= cut
		hw = max(1, hw-(over-cut))
	}
	return join(core.Truncate(host, hw), core.Truncate(db, dw))
}
