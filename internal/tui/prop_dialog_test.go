package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
	dbconn "github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/propsheet"
)

// testPage is a one-row page whose apply runs write with the row's text. loads
// counts its loads, so a test can tell a page that reloaded from one that kept
// its edits; row is the row of its latest load.
type testPage struct {
	title string
	loads atomic.Int32
	row   *propsheet.TextRow
	write func(ctx context.Context, text string) error
}

func (p *testPage) page() propPage {
	return propPage{title: p.title, load: func(context.Context) (*propsheet.Form, propApply, error) {
		p.loads.Add(1)
		row := propsheet.Text("Value", "loaded", 20)
		p.row = row
		return propsheet.NewForm(row), func(ctx context.Context) error {
			if !row.Dirty() {
				return nil
			}
			return p.write(ctx, row.Value())
		}, nil
	}}
}

// commentOn writes text as schema s's comment through pgmo, so the statement
// observer sees it as any page's write.
func commentOn(sc *dbconn.ServerConn, s string) func(ctx context.Context, text string) error {
	return func(ctx context.Context, text string) error {
		return sc.Server.DatabaseRef(pgmotest.DefaultDatabase).SchemaRef(s).SetComment(ctx, text)
	}
}

// openPages shows pages on a fake connection, loads every one and edits each
// row, returning the dialog with every page dirty.
func openPages(t *testing.T, pages ...*testPage) (*App, *PropDialog, *pgmotest.Fake) {
	t.Helper()
	a := newTestApp()
	f := pgmotest.New(t)
	sc := &dbconn.ServerConn{Server: f.Server()}
	for _, p := range pages {
		if p.write == nil {
			p.write = commentOn(sc, p.title)
		}
	}
	d := a.propDialog()
	if !d.show(sc, pgmotest.DefaultDatabase, "Test Properties", "left", "right", func() []propPage {
		return slicex.Map(pages, func(p *testPage) propPage { return p.page() })
	}) {
		t.Fatal("show refused an open connection")
	}
	for i, p := range pages {
		d.SelectPage(i)
		drainUntil(t, a, func() bool { return d.PageState(i) == propsheet.PageReady }, p.title+" to load")
		p.row.Edit("edited " + p.title)
	}
	return a, d, f
}

func comments(f *pgmotest.Fake) []string {
	var out []string
	for _, q := range f.Queries() {
		if strings.HasPrefix(q.Text, "COMMENT ON") {
			out = append(out, q.Text)
		}
	}
	return out
}

// Apply runs every dirty page in order, then reloads them all.
func TestPropDialogApplyWritesEveryDirtyPage(t *testing.T) {
	g, p := &testPage{title: "a"}, &testPage{title: "b"}
	a, d, f := openPages(t, g, p)
	d.runApply(false)
	drainUntil(t, a, func() bool { return !d.Applying() && a.statusText == "Properties saved" }, "the apply to finish")
	if got := comments(f); len(got) != 2 || !strings.Contains(got[0], "SCHEMA a") || !strings.Contains(got[1], "SCHEMA b") {
		t.Fatalf("sent %q, want a's comment then b's", got)
	}
	drainUntil(t, a, func() bool { return d.PageState(d.CurrentPage()) == propsheet.PageReady && !d.Dirty() }, "the reload")
	if d.Message() != "" {
		t.Errorf("message %q after a clean apply", d.Message())
	}
}

// What an apply notes reaches the status bar after "Properties saved" — the
// only place left once OK closes the dialog — and, on Apply, the dialog's own
// message, which stands through the reload.
func TestPropDialogReportsApplyNotes(t *testing.T) {
	const note = "waits for a reload."
	for _, ok := range []bool{false, true} {
		p := &testPage{title: "a"}
		a, d, _ := openPages(t, p)
		write := p.write
		p.write = func(ctx context.Context, text string) error {
			noteApply(ctx, note)
			return write(ctx, text)
		}
		d.runApply(ok)
		drainUntil(t, a, func() bool { return !d.Applying() && a.statusText == "Properties saved. "+note }, "the noted apply")
		if ok {
			if d.Visible() {
				t.Error("OK left the dialog open")
			}
			continue
		}
		drainUntil(t, a, func() bool { return d.PageState(0) == propsheet.PageReady && !d.Dirty() }, "the reload")
		if d.Message() != note {
			t.Errorf("message %q, want the note", d.Message())
		}
	}
}

// A failed Apply reloads the pages whose statements reached the server — one
// that completed, and the failing one if it wrote before failing — and leaves
// the others with their edits and the server's error on the message line.
func TestPropDialogFailedApplyReloadsOnlyWhatLanded(t *testing.T) {
	boom := errors.New("boom")
	for _, tc := range []struct {
		name            string
		failWrites      bool // the failing page writes a statement first
		wantFailedDirty bool
	}{
		{"failing page wrote nothing", false, true},
		{"failing page wrote first", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			landed, failing, untouched := &testPage{title: "a"}, &testPage{title: "b"}, &testPage{title: "c"}
			a, d, _ := openPages(t, landed, failing, untouched)
			ok := landed.write
			failing.write = func(ctx context.Context, text string) error {
				if tc.failWrites {
					if err := ok(ctx, text); err != nil {
						return err
					}
				}
				return boom
			}
			loads := [3]int32{landed.loads.Load(), failing.loads.Load(), untouched.loads.Load()}
			d.runApply(false)
			drainUntil(t, a, func() bool { return !d.Applying() && d.Message() != "" }, "the apply to fail")
			if d.Message() != "boom" {
				t.Errorf("message %q, want the error", d.Message())
			}
			if st := d.PageState(0); st == propsheet.PageReady && d.PageForm(0).Dirty() {
				t.Error("the page that landed kept its edits: the next Apply re-sends them")
			}
			if got := d.PageForm(1) != nil && d.PageForm(1).Dirty(); got != tc.wantFailedDirty {
				t.Errorf("failing page dirty = %v, want %v", got, tc.wantFailedDirty)
			}
			if !d.PageForm(2).Dirty() || untouched.loads.Load() != loads[2] {
				t.Error("a page after the failure lost its edits")
			}
		})
	}
}

// Script Changes runs the same applies under WithScript: the statements land in
// a new query window, nothing is sent, and every edit stays.
func TestPropDialogScriptChangesSendsNothing(t *testing.T) {
	a, d, f := openPages(t, &testPage{title: "a"})
	d.runScript()
	drainUntil(t, a, func() bool { return a.activeQueryPanel() != nil }, "the query window")
	if got := a.activeQueryPanel().editor.Text(); !strings.Contains(got, "COMMENT ON SCHEMA a IS 'edited a';") {
		t.Errorf("script %q", got)
	}
	if got := comments(f); len(got) != 0 {
		t.Errorf("Script Changes sent %q", got)
	}
	if !d.Dirty() {
		t.Error("Script Changes dropped the edits")
	}
}

// Nothing dirty: no statement, and Script Changes says so.
func TestPropDialogScriptChangesWithNothingToScript(t *testing.T) {
	a, d, _ := openPages(t, &testPage{title: "a"})
	d.PageForm(0).Revert()
	d.runScript()
	if d.Message() != "No changes to script." {
		t.Errorf("message %q", d.Message())
	}
	if a.activeQueryPanel() != nil {
		t.Error("an empty script opened a query window")
	}
}

// A closed connection is refused before any page loads.
func TestPropDialogRefusesAClosedConnection(t *testing.T) {
	a := newTestApp()
	if a.propDialog().show(nil, "", "T", "", "", func() []propPage { t.Fatal("pages built"); return nil }) {
		t.Error("show accepted no connection")
	}
	if a.statusText != notConnectedMessage {
		t.Errorf("status %q", a.statusText)
	}
}

// committed: a scripted run commits nothing; a real one every step before the
// stop, and the stopping step only if it wrote.
func TestApplyProgressCommitted(t *testing.T) {
	p := applyProgress{stopped: 2, wrote: true}
	for i, want := range []bool{true, true, true, false} {
		if p.committed(i) != want {
			t.Errorf("committed(%d) = %v", i, !want)
		}
	}
	p.wrote = false
	if p.committed(2) {
		t.Error("a failing step that wrote nothing counted as committed")
	}
	if (applyProgress{stopped: 3, scripted: true}).committed(0) {
		t.Error("a scripted step counted as committed")
	}
}

// runApplySteps learns from pgmo's statement observer which step wrote.
func TestRunApplyStepsSeesWhatWrote(t *testing.T) {
	f := pgmotest.New(t)
	sc := &dbconn.ServerConn{Server: f.Server()}
	write := commentOn(sc, "x")
	boom := errors.New("boom")
	p, err := runApplySteps(t.Context(), []propApply{
		func(ctx context.Context) error { return write(ctx, "1") },
		nil,
		func(ctx context.Context) error { _ = write(ctx, "2"); return boom },
	})
	if !errors.Is(err, boom) || p.completed != 1 || p.stopped != 2 || !p.wrote {
		t.Errorf("progress %+v, err %v", p, err)
	}
	ctx, _ := pgmo.WithScript(t.Context())
	if p, _ := runApplySteps(ctx, []propApply{func(ctx context.Context) error { return write(ctx, "3") }}); !p.scripted || p.committed(0) {
		t.Errorf("scripted progress %+v", p)
	}
}

func TestPropCancelledMessage(t *testing.T) {
	ctx, _ := pgmo.WithScript(t.Context())
	if got := propCancelledMessage(ctx, 1, 2); got != "Script Changes cancelled." {
		t.Errorf("scripted: %q", got)
	}
	if got := propCancelledMessage(t.Context(), 0, 2); !strings.Contains(got, "may already have been saved") {
		t.Errorf("none completed: %q", got)
	}
	if got := propCancelledMessage(t.Context(), 1, 2); !strings.Contains(got, "1 of 2") {
		t.Errorf("one completed: %q", got)
	}
}

// Every family with a sheet has Properties..., last after Refresh, opening
// that sheet with its pages on the database the node belongs to ("" for a
// cluster-wide object); every other node has none yet.
func TestPropertiesMenuItem(t *testing.T) {
	a := newTestApp()
	f := pgmotest.New(t)
	// General's read is refused: the test is about what opens, not its rows.
	sc := &dbconn.ServerConn{Server: f.Server()}
	f.On("SELECT", pgmotest.Fail(errors.New("not answered here")))
	f.Database("db").On("SELECT", pgmotest.Fail(errors.New("not answered here")))
	for _, tc := range []struct {
		data     nodeData
		title    string
		database string
		pages    []string
	}{
		{nodeData{Type: NodeSchema, Name: "app", DBName: "db"}, "Schema Properties", "db",
			[]string{"General", "Privileges", "Default Privileges", "Comment"}},
		{nodeData{Type: NodeSequence, Schema: "app", Name: "s", DBName: "db"}, "Sequence Properties", "db",
			[]string{"General", "Privileges", "Comment"}},
		{nodeData{Type: NodeDatabase, Name: "db", DBName: "db"}, "Database Properties", "db",
			[]string{"General", "Options", "Parameters", "Privileges", "Default Privileges", "Comment"}},
		{nodeData{Type: NodeLoginRole, Name: "alice"}, "Role Properties", "",
			[]string{"General", "Member Of", "Members", "Parameters", "Comment"}},
		{nodeData{Type: NodeGroupRole, Name: "staff"}, "Role Properties", "",
			[]string{"General", "Member Of", "Members", "Parameters", "Comment"}},
		{nodeData{Type: NodeTablespace, Name: "fast"}, "Tablespace Properties", "",
			[]string{"General", "Options", "Privileges", "Comment"}},
		{nodeData{Type: NodeExtension, Name: "hstore", DBName: "db"}, "Extension Properties", "db",
			[]string{"General", "Members", "Comment"}},
		{nodeData{Type: NodeTable, Schema: "app", Name: "t", DBName: "db"}, "Table Properties", "db",
			[]string{"General", "Columns", "Constraints", "Storage", "Privileges", "Comment"}},
		{nodeData{Type: NodeView, Schema: "app", Name: "v", DBName: "db"}, "View Properties", "db",
			[]string{"General", "Definition", "Columns", "Privileges", "Comment"}},
		{nodeData{Type: NodeMaterializedView, Schema: "app", Name: "mv", DBName: "db"}, "Materialized View Properties", "db",
			[]string{"General", "Definition", "Columns", "Storage", "Privileges", "Comment"}},
		{nodeData{Type: NodeIndex, Schema: "app", Name: "i", Table: "t", Relation: NodeTable, DBName: "db"}, "Index Properties", "db",
			[]string{"General", "Storage", "Fragmentation", "Comment"}},
		{nodeData{Type: NodeIndex, Schema: "app", Name: "i", Table: "mv", Relation: NodeMaterializedView, DBName: "db"}, "Index Properties", "db",
			[]string{"General", "Storage", "Fragmentation", "Comment"}},
		{nodeData{Type: NodeFunction, Schema: "app", Name: "f", Args: "integer", DBName: "db"}, "Function Properties", "db",
			[]string{"General", "Options", "Parameters", "Definition", "Privileges", "Comment"}},
		{nodeData{Type: NodeProcedure, Schema: "app", Name: "p", DBName: "db"}, "Procedure Properties", "db",
			[]string{"General", "Parameters", "Definition", "Privileges", "Comment"}},
		{nodeData{Type: NodePublication, Name: "pub", DBName: "db"}, "Publication Properties", "db",
			[]string{"General", "Tables", "Filter Rows", "Published Tables"}},
		{nodeData{Type: NodeSubscription, Name: "sub", DBName: "db"}, "Subscription Properties", "db",
			[]string{"General", "Tables"}},
		{nodeData{Type: NodeSettings}, "Server Settings", "", []string{"Settings", "Configuration Files"}},
		{nodeData{Type: NodeSetting, Name: "work_mem"}, "Server Settings", "", []string{"Settings", "Configuration Files"}},
	} {
		tc.data.conn = sc
		items := a.contextMenuItemsForNode(&explorerNode{label: "x", data: tc.data})
		if got := menuLabels(items); len(got) < 2 || got[len(got)-2] != "Refresh" || got[len(got)-1] != propertiesMenuLabel {
			t.Fatalf("%s menu = %v, want Refresh then %s last", tc.title, got, propertiesMenuLabel)
		}
		items[len(items)-1].Action()
		d := a.propDialog()
		if !d.Visible() || d.Title() != tc.title {
			t.Fatalf("Properties opened %q (visible %v), want %q", d.Title(), d.Visible(), tc.title)
		}
		titles := slicex.Map(d.pages, func(p propPage) string { return p.title })
		if !slices.Equal(titles, tc.pages) {
			t.Errorf("%s pages %q, want %q", tc.title, titles, tc.pages)
		}
		if d.database != tc.database {
			t.Errorf("%s reads database %q, want %q", tc.title, d.database, tc.database)
		}
		drainUntil(t, a, func() bool { return d.PageState(0) == propsheet.PageError }, "General's load")
		d.Dismiss()
	}
	for _, data := range []nodeData{{Type: NodeTrigger}, {Type: NodeSchemas}, {Type: NodeSequences}, {Type: NodeDatabases},
		{Type: NodeRoles}, {Type: NodeColumn}, {Type: NodeIndex, Relation: NodeForeignTable}} {
		nt := data.Type
		data.conn = sc
		n := &explorerNode{label: "x", data: data}
		if slices.Contains(menuLabels(a.contextMenuItemsForNode(n)), propertiesMenuLabel) {
			t.Errorf("%s offers Properties before its sheet exists", nodeTypeName(nt))
		}
	}
}

// probedConn is a connection over a fake probed as the non-superuser "app",
// holding its own privileges and grp's (an inheriting member), not other's,
// with ADMIN OPTION on managed and CREATEROLE.
func probedConn(t *testing.T, version pgmo.ServerVersion) *dbconn.ServerConn {
	t.Helper()
	f := pgmotest.New(t)
	f.Version = version
	f.On("pg_control_system", pgmotest.Rows([]any{int64(77)}))
	f.On("pg_has_role", pgmotest.Rows([]any{"app", false, true, false, false, false, []string{}, []string{},
		[]string{"app", "grp", "other", "managed"}, []bool{true, true, false, false}, []bool{false, false, false, true}, []bool{false, false, false, false}}))
	sc := &dbconn.ServerConn{Server: f.Server()}
	sc.ProbeCapabilities(t.Context())
	if !sc.Capabilities().Probed() {
		t.Fatal("the probe did not land")
	}
	return sc
}

// formHasNote reports whether f has a Note row containing text.
func formHasNote(f *propsheet.Form, text string) bool {
	for _, r := range f.Rows() {
		if n, ok := r.(*propsheet.NoteRow); ok && strings.Contains(n.Text(), text) {
			return true
		}
	}
	return false
}

// A page whose writes need the owner's privileges comes up read-only, under
// the banner and with no apply, for a role not holding them; editable for the
// owner, an inheriting member of it, an owner the probe never saw, and on an
// unprobed connection. A page with nothing to write is left alone.
func TestOwnerGatedPage(t *testing.T) {
	sc := probedConn(t, 160000)
	unprobed := &dbconn.ServerConn{Server: pgmotest.New(t).Server()}
	noop := func(context.Context) error { return nil }
	for _, tc := range []struct {
		sc       *dbconn.ServerConn
		owner    string
		readOnly bool
	}{
		{sc, "other", true},
		{sc, "app", false},
		{sc, "grp", false},
		{sc, "created_since", false},
		{unprobed, "other", false},
	} {
		form, apply, err := ownerGated(tc.sc, propsheet.NewForm(propsheet.Text("Value", "x", 10)), noop, tc.owner)
		if err != nil {
			t.Fatal(err)
		}
		banner := formHasNote(form, "Read-only: this role cannot change these settings. Requires the privileges of its owner ("+tc.owner+")")
		if form.ReadOnly() != tc.readOnly || (apply == nil) != tc.readOnly || banner != tc.readOnly {
			t.Errorf("owner %s: read-only %v, apply %v, banner %v; want read-only %v",
				tc.owner, form.ReadOnly(), apply != nil, banner, tc.readOnly)
		}
	}
	form, _, _ := ownerGated(sc, propsheet.NewForm(), nil, "other")
	if form.ReadOnly() || len(form.Rows()) != 0 {
		t.Error("a page with nothing to write was gated")
	}
}

// The Privileges page is also offered on a grant option the role holds.
func TestPrivilegesGatedPage(t *testing.T) {
	sc := probedConn(t, 160000)
	noop := func(context.Context) error { return nil }
	held := []pgmo.PrivilegeGrant{{Grantee: "grp", Privilege: pgmo.PrivilegeUsage, Grantable: true}}
	if _, apply, _ := privilegesGated(sc, propsheet.NewForm(), noop, "other", held); apply == nil {
		t.Error("withheld from a holder of a grant option")
	}
	if _, apply, _ := privilegesGated(sc, propsheet.NewForm(), noop, "other", nil); apply != nil {
		t.Error("offered to a role with neither ownership nor a grant option")
	}
}

// The server's warnings are noted, the first few and that there were more; a
// notice of what a write did is not.
func TestWarningNotes(t *testing.T) {
	var got []string
	h := warningNotes(func(s string) { got = append(got, s) })
	send := func(severity, msg string) {
		// Severity is in the server's language; only the other is a fixed word.
		h(&pgconn.Notice{Severity: "WARNUNG", SeverityUnlocalized: severity, Message: msg})
	}
	send("NOTICE", "drop cascades to view v")
	if got != nil {
		t.Errorf("a notice was noted: %q", got)
	}
	for _, m := range []string{"a", "b", "c", "d"} {
		send("WARNING", m)
	}
	if want := []string{"Server warning: a.", "Server warning: b.", "There were more warnings."}; !slices.Equal(got, want) {
		t.Errorf("noted %q, want %q", got, want)
	}
}
