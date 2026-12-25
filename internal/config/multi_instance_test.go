package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/radix29/gokit/slicex"
)

// S13: two pgms instances each load config.json at start and save whenever
// they connect. These pin that a save replays only its own process's changes
// onto the file as it is now, instead of writing back the list it loaded.

func hostsOf(conns []Connection) []string {
	out := slicex.Map(conns, func(c Connection) string { return c.Host })
	slices.Sort(out)
	return out
}

func TestSaveKeepsAConnectionAnotherInstanceSaved(t *testing.T) {
	scratchConfigDir(t)
	a, b := Load(), Load()

	a.AddOrUpdate(Connection{Host: "from-a", User: "alice", Password: "pa", RememberPassword: true})
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	b.AddOrUpdate(Connection{Host: "from-b", User: "alice", Password: "pb", RememberPassword: true})
	if err := b.Save(); err != nil {
		t.Fatal(err)
	}

	got := Load()
	if s := hostsOf(got.Connections); !slices.Equal(s, []string{"from-a", "from-b"}) {
		t.Fatalf("saved connections = %v, want both instances'", s)
	}
	for _, c := range got.Connections {
		if want := map[string]string{"from-a": "pa", "from-b": "pb"}[c.Host]; c.Password != want {
			t.Errorf("%s password = %q, want %q", c.Host, c.Password, want)
		}
	}
	// b's own list picks the other instance's entry up, password opened.
	if s := hostsOf(b.Connections); !slices.Equal(s, []string{"from-a", "from-b"}) {
		t.Errorf("b's in-memory list after Save = %v, want both", s)
	}
	for _, c := range b.Connections {
		if c.Host == "from-a" && c.Password != "pa" {
			t.Errorf("from-a password in b = %q, want pa", c.Password)
		}
	}
}

func TestSaveDoesNotResurrectAConnectionAnotherInstanceRemoved(t *testing.T) {
	scratchConfigDir(t)
	seed := Load()
	seed.AddOrUpdate(Connection{Host: "doomed", User: "alice"})
	if err := seed.Save(); err != nil {
		t.Fatal(err)
	}

	a, b := Load(), Load()
	if !a.RemoveConnection(a.Connections[0].Name) {
		t.Fatal("setup: nothing removed")
	}
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	b.AddOrUpdate(Connection{Host: "kept", User: "alice"})
	if err := b.Save(); err != nil {
		t.Fatal(err)
	}

	if s := hostsOf(Load().Connections); !slices.Equal(s, []string{"kept"}) {
		t.Errorf("saved connections = %v, want [kept] — b wrote back the entry a removed", s)
	}
}

func TestSaveKeepsASettingAnotherInstanceChanged(t *testing.T) {
	scratchConfigDir(t)
	a, b := Load(), Load()

	a.IconStyle = IconStylePortable
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	b.IndentWidth = 2
	if err := b.Save(); err != nil {
		t.Fatal(err)
	}

	got := Load()
	if got.IconStyle != IconStylePortable || got.IndentWidth != 2 {
		t.Errorf("IconStyle %v, IndentWidth %d; want both instances' changes", got.IconStyle, got.IndentWidth)
	}
	// A later save by a, who never touched IndentWidth, keeps b's value.
	a.AddOrUpdate(Connection{Host: "x"})
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	if got := Load(); got.IndentWidth != 2 {
		t.Errorf("IndentWidth = %d after a's next save, want b's 2", got.IndentWidth)
	}
}

// A failed save keeps the pending operations for the next one.
func TestSaveFailureKeepsPendingChanges(t *testing.T) {
	dir := scratchConfigDir(t)
	a := Load()
	a.AddOrUpdate(Connection{Host: "pending"})
	// A directory where config.json should be makes the write fail.
	if err := os.MkdirAll(filepath.Join(dir, "config.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := a.Save(); err == nil {
		t.Fatal("Save over a directory succeeded")
	}
	if err := os.Remove(filepath.Join(dir, "config.json")); err != nil {
		t.Fatal(err)
	}
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	if s := hostsOf(Load().Connections); !slices.Equal(s, []string{"pending"}) {
		t.Errorf("saved connections = %v, want [pending]", s)
	}
}

// First run with two instances: both find no key and generate one. Exactly one
// key may end up in use, or the loser's passwords are sealed with a key that
// is no longer on disk.
func TestConcurrentFirstRunsAgreeOnOneKey(t *testing.T) {
	for range 20 {
		dir := t.TempDir()
		const n = 8
		keys := make([][]byte, n)
		errs := make([]error, n)
		var wg sync.WaitGroup
		for i := range n {
			wg.Go(func() { keys[i], errs[i] = loadOrCreateKey(dir) })
		}
		wg.Wait()
		onDisk, err := os.ReadFile(filepath.Join(dir, keyFileName))
		if err != nil {
			t.Fatal(err)
		}
		for i := range n {
			if errs[i] != nil {
				t.Fatalf("loadOrCreateKey #%d: %v", i, errs[i])
			}
			if !bytes.Equal(keys[i], onDisk) {
				t.Fatalf("caller #%d got a key that is not the one on disk", i)
			}
		}
	}
}

// U9: two instances saving at the same instant. Each keeps re-saving its own
// connection with a new ExtraProperties (outside the dedup name); after every
// save its latest value must be on disk. Without the file lock the other instance's re-read can predate
// this write and its own write then drops it.
func TestConcurrentSavesDoNotLoseEachOther(t *testing.T) {
	scratchConfigDir(t)
	const rounds = 200
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for g := range 2 {
		wg.Go(func() {
			c := Load()
			server := fmt.Sprintf("inst%d", g)
			for i := range rounds {
				c.AddOrUpdate(Connection{Host: server, ExtraProperties: strconv.Itoa(i)})
				if err := c.Save(); err != nil {
					errs[g] = err
					return
				}
				if got := extraOf(Load().Connections, server); got != strconv.Itoa(i) {
					errs[g] = fmt.Errorf("%s round %d: on disk ExtraProperties = %q, want %d — a concurrent save dropped it", server, i, got, i)
					return
				}
			}
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

func extraOf(conns []Connection, server string) string {
	for _, c := range conns {
		if c.Host == server {
			return c.ExtraProperties
		}
	}
	return "<missing>"
}

// S1: base is a deep copy, so a setting changed in place — a map entry, or a
// slice inside one — still differs from it and is saved. A shallow snapshot
// shares the map, compares equal to itself, and drops the change. pgms has no
// map or slice setting yet (gossms's were Extended Events'), so this pins
// deepCopy on a struct shaped like one, ready for the first.
func TestDeepCopySharesNothing(t *testing.T) {
	type view struct{ Hidden []string }
	type settings struct {
		Columns map[string][]string
		Views   map[string]view
		Ptr     *view
		Any     any
	}
	orig := settings{
		Columns: map[string][]string{"s": {"name"}},
		Views:   map[string]view{"v": {Hidden: []string{"a"}}},
		Ptr:     &view{Hidden: []string{"p"}},
		Any:     []string{"x"},
	}
	cp := deepCopy(reflect.ValueOf(orig)).Interface().(settings)

	orig.Columns["s"][0] = "timestamp"
	orig.Columns["t"] = []string{"action:x"}
	orig.Views["v"].Hidden[0] = "b"
	orig.Ptr.Hidden[0] = "q"
	orig.Any.([]string)[0] = "y"

	if !reflect.DeepEqual(cp, settings{
		Columns: map[string][]string{"s": {"name"}},
		Views:   map[string]view{"v": {Hidden: []string{"a"}}},
		Ptr:     &view{Hidden: []string{"p"}},
		Any:     []string{"x"},
	}) {
		t.Errorf("the copy saw in-place writes to the original: %+v", cp)
	}
	if reflect.DeepEqual(cp, orig) {
		t.Error("the copy compares equal to the changed original, so mergeSettings would drop the change")
	}
}

// A map setting merges entry by entry: only this process's edits and
// deletions win over what another instance saved (gossms 8a3071a).
func TestSettingsMapsMergeOnlyChangedEntries(t *testing.T) {
	base := &Config{TreeStyles: map[ColorTheme]TreeStyle{
		ThemeDark: TreeStylePlus, ThemeLight: TreeStylePlus, ThemeMC: TreeStylePlus,
	}}
	cur, dst := base.settingsSnapshot(), base.settingsSnapshot()
	cur.TreeStyles[ThemeDark] = TreeStyleLines // ours: an edit
	delete(cur.TreeStyles, ThemeLight)         // ours: a deletion
	delete(dst.TreeStyles, ThemeMC)            // theirs: a deletion
	dst.TreeStyles[ThemeMCRetro] = TreeStylePlus
	mergeSettings(cur, base, dst)
	want := map[ColorTheme]TreeStyle{ThemeDark: TreeStyleLines, ThemeMCRetro: TreeStylePlus}
	if !reflect.DeepEqual(dst.TreeStyles, want) {
		t.Errorf("merged = %v, want %v", dst.TreeStyles, want)
	}
	dst.TreeStyles[ThemeDark] = TreeStylePlus
	if cur.TreeStyles[ThemeDark] != TreeStyleLines {
		t.Error("the merge aliased this process's settings")
	}

	empty := new(Config)
	mergeSettings(cur, nil, empty)
	if empty.TreeStyles[ThemeDark] != TreeStyleLines {
		t.Error("a first entry was not added to a nil destination")
	}
	empty.TreeStyles = nil
	mergeSettings(new(Config), base, empty)
	if len(empty.TreeStyles) != 0 {
		t.Errorf("deleting from a cleared map restored %v", empty.TreeStyles)
	}
}

// The same through the file: two instances each setting one theme's tree
// style keep both.
func TestTreeStylesOfTwoInstancesBothSurvive(t *testing.T) {
	scratchConfigDir(t)
	a, b := Load(), Load()
	a.SetTreeStyle(ThemeDark, TreeStyleLines)
	b.SetTreeStyle(ThemeMC, TreeStylePlus)
	for _, c := range []*Config{a, b} {
		if err := c.Save(); err != nil {
			t.Fatal(err)
		}
	}
	got := Load()
	if got.TreeStyleFor(ThemeDark) != TreeStyleLines || got.TreeStyleFor(ThemeMC) != TreeStylePlus {
		t.Errorf("tree styles = %v, want both instances' choices", got.TreeStyles)
	}
}
