package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/tui/gate"
	"github.com/radix29/tuikit/propsheet"
)

// new_extension_dialog.go is New Extension (P8.7b, a database's Extensions
// folder): General (the extension, from those the server has and the database
// has not installed, its version, schema and CASCADE) — one CREATE EXTENSION —
// then Comment. A trusted extension needs CREATE on the database
// (gate.SchemaCreateRights, the menu's gate), any other a superuser
// (gate.TablespaceCreateRights, refused when picked). An extension has no ACL
// and no owner to name, so neither a Privileges page nor an Owner row. gossms
// has no counterpart.

// nextPrefetch is everything New Extension reads before it opens.
type nextPrefetch struct {
	// available are the extensions the server has a control file for and the
	// database has not installed, by name.
	available []*pgmo.AvailableExtension
	schemas   []*pgmo.Schema
}

func fetchNewExtensionPrefetch(ctx context.Context, sc *db.ServerConn, at fetchScope) (*nextPrefetch, error) {
	dbName := at.database
	d := sc.Server.DatabaseRef(dbName)
	all, err := d.AvailableExtensions(ctx, pgmo.ObjectFilter{})
	if err != nil {
		return nil, err
	}
	system := false
	schemas, err := d.Schemas(ctx, pgmo.ObjectFilter{System: &system})
	if err != nil {
		return nil, err
	}
	return &nextPrefetch{available: notInstalled(all), schemas: schemas}, nil
}

// notInstalled is the extensions of all the database has not installed.
func notInstalled(all []*pgmo.AvailableExtension) []*pgmo.AvailableExtension {
	var out []*pgmo.AvailableExtension
	for _, e := range all {
		if e.InstalledVersion == "" {
			out = append(out, e)
		}
	}
	return out
}

// NewExtensionDialog is the New Extension dialog.
type NewExtensionDialog struct {
	dbFolderDialog[nextPrefetch]
}

// NewNewExtensionDialog creates the dialog and wires its callbacks.
func NewNewExtensionDialog(app *App) *NewExtensionDialog {
	d := &NewExtensionDialog{}
	d.init(app, newObjectConfig[nextPrefetch]{
		title: "New Extension",
		noun:  "Extension",
		pages: []string{"General", "Comment"},
		fetch: fetchNewExtensionPrefetch,
		build: d.build,
		refresh: func(sc *db.ServerConn) {
			d.app.explorer.ReloadFolders(sc, folderOf(d.dbName, extensionFolders...))
		},
	})
	return d
}

// extensionDefaultItem is the Schema picker's "leave SCHEMA off" entry: the
// first schema of the search_path, or the one the control file fixes.
const extensionDefaultItem = "(default)"

// extensionVersionChoice is the Version picker's items for e: its default
// first, which leaves VERSION off, then every installable version. version
// maps an item back to what VERSION names, "" for the default.
func extensionVersionChoice(e *pgmo.AvailableExtension) (items []string, version func(item string) string) {
	first := "(default)"
	if e.DefaultVersion != "" {
		first = "(default: " + e.DefaultVersion + ")"
	}
	items = []string{first}
	for _, v := range e.Versions {
		items = append(items, v.Version)
	}
	return items, func(item string) string {
		if item == first {
			return ""
		}
		return item
	}
}

// extensionVersionOf is the version of e that an install of version ("" for
// the default) gets, nil when the server lists none.
func extensionVersionOf(e *pgmo.AvailableExtension, version string) *pgmo.AvailableExtensionVersion {
	if version == "" {
		version = e.DefaultVersion
	}
	for i := range e.Versions {
		if e.Versions[i].Version == version {
			return &e.Versions[i]
		}
	}
	return nil
}

// extensionTrust is the Install row's text for v: who may install it.
func extensionTrust(v *pgmo.AvailableExtensionVersion) string {
	switch {
	case v == nil:
		return "(unknown)"
	case !v.Superuser:
		return "any role with CREATE on the database"
	case v.Trusted:
		return "trusted: any role with CREATE on the database"
	}
	return "a superuser"
}

func (d *NewExtensionDialog) build(pf *nextPrefetch) {
	sc, dbName := d.sc, d.dbName
	if len(pf.available) == 0 {
		d.forms[0] = propsheet.NewForm(
			propsheet.Section("Extension"),
			propsheet.Note("Every extension the server has is installed in "+dbName+"."),
		)
		d.forms[1], d.applyFns[1] = newCommentForm(func(context.Context, string) error { return nil })
		d.objectName = func() string { return "" }
		d.preflight = func() error { return errors.New("there is no extension left to install") }
		return
	}
	names := slicex.Map(pf.available, func(e *pgmo.AvailableExtension) string { return e.Name })
	ext := propsheet.Select("Extension", names, 0)
	version := propsheet.Select("Version", nil, 0)
	schemaItems, _ := schemaPickerItems(pf.schemas, "")
	schema := propsheet.Select("Schema", append([]string{extensionDefaultItem}, schemaItems...), 0)
	cascade := propsheet.Check("Install what it requires (CASCADE)", false)
	comment := propsheet.Static("Description", "")
	requires := propsheet.Static("Requires", "")
	install := propsheet.Static("Installed by", "")
	relocatable := propsheet.Static("Relocatable", "")
	// A block, so that a pick the server lists no such version of clears what
	// the last one said.
	control := propsheet.NewStaticBlock(comment, install, requires, relocatable)

	picked := func() *pgmo.AvailableExtension { return pf.available[ext.Selected()] }
	var versionOf func(string) string
	// Browsing the open lists fires every item's change, so what a pick
	// replaces is kept: each extension's version, and the schema while a
	// control file fixes it. Both come back through Edit, which leaves the
	// row dirty for the discard prompt.
	keptVersion := make(map[*pgmo.AvailableExtension]int)
	keptSchema := 0
	// sync follows the picked extension and version: the versions offered,
	// and what the control file says of the one to be installed.
	syncVersion := func() {
		e := picked()
		v := extensionVersionOf(e, versionOf(version.Value()))
		// A control file fixing the schema refuses any other.
		fixed := v != nil && v.Schema != ""
		switch {
		case fixed && schema.Enabled():
			keptSchema = schema.Selected()
			schema.SetSelected(0)
			schema.SetEnabled(false)
		case !fixed && !schema.Enabled():
			schema.SetEnabled(true)
			schema.Edit(keptSchema)
		}
		if v == nil {
			control.Set(e.Comment, extensionTrust(v))
			return
		}
		control.Set(cmp.Or(v.Comment, e.Comment), extensionTrust(v),
			orNone(strings.Join(v.Requires, ", ")), boolStr(v.Relocatable))
	}
	syncExtension := func() {
		var items []string
		items, versionOf = extensionVersionChoice(picked())
		version.SetItems(items)
		version.SetSelected(0)
		version.Edit(keptVersion[picked()])
		syncVersion()
	}
	ext.SetOnChange(func(string) { syncExtension() })
	version.SetOnChange(func(string) {
		keptVersion[picked()] = version.Selected()
		syncVersion()
	})
	syncExtension()

	d.forms[0] = propsheet.NewForm(
		propsheet.Section("Extension"),
		ext,
		version,
		schema,
		propsheet.Static("Database", dbName),
		cascade,
		propsheet.Section("Control file"),
		comment,
		requires,
		install,
		relocatable,
		propsheet.Note("Schema is where the extension puts its objects; (default) is the first schema of the search path, or the one its control file names."),
	)

	var req pgmo.CreateExtensionRequest
	d.objectName = func() string { return pgsql.QuoteIdent(ext.Value()) }
	d.preflight = func() error {
		e := picked()
		ver := versionOf(version.Value())
		if v := extensionVersionOf(e, ver); v != nil && v.Superuser && !v.Trusted &&
			!gate.RightsAllow(gate.FactsOf(sc), gate.Target{}, gate.TablespaceCreateRights()...) {
			return fmt.Errorf("extension %s is not trusted: installing it needs SUPERUSER", pgsql.QuoteIdent(e.Name))
		}
		req = pgmo.CreateExtensionRequest{Name: e.Name, Version: ver, Cascade: cascade.Checked()}
		if s := schema.Value(); schema.Enabled() && s != extensionDefaultItem {
			req.Schema = s
		}
		return nil
	}
	d.applyFns[0] = func(ctx context.Context) error {
		_, err := sc.Server.DatabaseRef(dbName).CreateExtension(ctx, req)
		return err
	}
	d.forms[1], d.applyFns[1] = newCommentForm(func(ctx context.Context, text string) error {
		return sc.Server.DatabaseRef(dbName).ExtensionRef(req.Name).SetComment(ctx, text)
	})
}

// orNone is s, or "(none)" when empty.
func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

// showNewExtensionDialog is the Extensions folder's New Extension....
func (a *App) showNewExtensionDialog(node *explorerNode) {
	sc := resolveConn(node)
	if !a.requireConn(sc) {
		return
	}
	a.newExtensionDialog().show(sc, node)
}
