package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/controls/editor"
)

// settingsInventory is testInventory's database on a server with a parameter of
// every context, and of every type.
func settingsInventory() *completionInventory {
	inv := testInventory()
	inv.settings = &completionSettings{list: []*pgmo.Setting{
		{Name: "DateStyle", Type: pgmo.SettingString, Context: pgmo.ContextUser},
		{Name: "allow_alter_system", Type: pgmo.SettingBool, Context: pgmo.ContextSighup},
		{Name: "autovacuum", Type: pgmo.SettingBool, Context: pgmo.ContextSighup},
		{Name: "block_size", Type: pgmo.SettingInteger, Context: pgmo.ContextInternal},
		{Name: "config_file", Type: pgmo.SettingString, Context: pgmo.ContextPostmaster},
		{Name: "data_directory", Type: pgmo.SettingString, Context: pgmo.ContextPostmaster},
		{Name: "enable_sort", Type: pgmo.SettingBool, Context: pgmo.ContextUser},
		{Name: "log_connections", Type: pgmo.SettingBool, Context: pgmo.ContextSuperuserBackend},
		{Name: "log_statement", Type: pgmo.SettingEnum, Context: pgmo.ContextSuperuser, EnumValues: []string{"none", "ddl", "mod", "all"}},
		{Name: "pg_stat.track", Type: pgmo.SettingEnum, Context: pgmo.ContextSuperuser, EnumValues: []string{"top", "all"}},
		{Name: "post_auth_delay", Type: pgmo.SettingInteger, Unit: "s", Context: pgmo.ContextBackend},
		{Name: "shared_buffers", Type: pgmo.SettingInteger, Unit: "8kB", Context: pgmo.ContextPostmaster},
		{Name: "ssl_max", Type: pgmo.SettingEnum, Context: pgmo.ContextSighup, EnumValues: []string{"", "TLSv1.2"}},
		{Name: "transaction_isolation", Type: pgmo.SettingEnum, Context: pgmo.ContextUser,
			EnumValues: []string{"serializable", "repeatable read"}},
		{Name: "verbosity", Type: pgmo.SettingEnum, Context: pgmo.ContextUser, EnumValues: []string{"terse", "default", "verbose"}},
		{Name: "work_mem", Type: pgmo.SettingInteger, Unit: "kB", Context: pgmo.ContextUser},
	}}
	return inv
}

func TestCompletionSettings(t *testing.T) {
	const (
		reset  = "DateStyle enable_sort log_statement pg_stat.track verbosity work_mem"
		set    = "DateStyle enable_sort log_statement pg_stat.track transaction_isolation verbosity work_mem"
		system = "autovacuum DateStyle enable_sort log_connections log_statement pg_stat.track post_auth_delay shared_buffers ssl_max verbosity work_mem"
		show   = "allow_alter_system autovacuum block_size config_file data_directory DateStyle enable_sort log_connections log_statement " +
			"pg_stat.track post_auth_delay shared_buffers ssl_max transaction_isolation verbosity work_mem"
	)
	for _, tc := range []struct{ text, want string }{
		// Names, by what the statement may do with them.
		{"SET |", set},
		{"SET LOCAL |", set},
		{"SET SESSION |", set},
		{"SHOW |", show},
		{"RESET |", reset},
		{"ALTER SYSTEM SET |", system},
		{"ALTER SYSTEM RESET |", system},
		{"ALTER DATABASE \"My db\" SET |", set},
		{"ALTER DATABASE d RESET |", reset},
		{"ALTER ROLE r SET |", set},
		{"ALTER ROLE ALL IN DATABASE d SET |", set},
		{"ALTER USER CURRENT_USER RESET |", reset},
		{"SELECT 1; SET |; SELECT 2", set},
		{"DO $$ BEGIN SET LOCAL |; END $$", set},
		// What is typed narrows them, whatever its case.
		{"SET WO|", "work_mem"},
		{"SET da|", "DateStyle"},
		{"SHOW size|", "block_size"},
		{"SHOW a|", "ALL allow_alter_system autovacuum data_directory DateStyle enable_sort log_statement pg_stat.track post_auth_delay shared_buffers ssl_max transaction_isolation"},
		{"SET pg_stat.|", "track"},
		{"SET PG_Stat.tr|", "track"},
		{"SET other.|", ""},
		// Values.
		{"SET enable_sort = |", "on off DEFAULT"},
		{"SET enable_sort =|", "on off DEFAULT"},
		{"SET LOCAL Enable_Sort TO of|", "off"},
		{"SET \"enable_sort\" TO |", "on off DEFAULT"},
		{"SET log_statement = |", "none ddl mod all DEFAULT"},
		{"SET log_statement = d|", "ddl mod DEFAULT"},
		{"SET pg_stat.track TO |", "top all DEFAULT"},
		{"ALTER SYSTEM SET ssl_max = |", "'' TLSv1.2 DEFAULT"},
		{"ALTER ROLE r IN DATABASE d SET verbosity = |", "terse default verbose DEFAULT"},
		{"SET work_mem = |", "DEFAULT"},
		{"SET unknown.one = |", "DEFAULT"},
		{"SET log_statement = '|'", ""},
		{"SET log_statement = \"|\"", ""},
		{"SET log_statement = none |", ""},
		{"SET DateStyle = iso, |", ""},
		// Words.
		{"SET work_mem |", "TO"},
		{"ALTER DATABASE d SET work_mem |", "TO FROM_CURRENT"},
		{"ALTER SYSTEM SET work_mem |", "TO"},
		{"ALTER SYSTEM |", "SET RESET"},
		{"SET TIME |", "ZONE"},
		{"SET TIME ZONE |", "LOCAL DEFAULT"},
		{"SET SESSION au|", "AUTHORIZATION"},
		{"ALTER DATABASE d SET tab|", "TABLESPACE"},
		// Not a parameter.
		{"SET ROLE |", ""},
		{"SET TRANSACTION |", ""},
		{"ALTER DATABASE d SET TABLESPACE |", ""},
		{"SHOW work_mem |", ""},
		{"UPDATE orders SET |", "id customer total"},
		{"SET work_mem = DEFAULT\nSELECT | FROM app.items", "id order_id sku items"},
	} {
		items, _ := completeIn(t, settingsInventory(), tc.text)
		got := slicex.Map(items, func(it editor.CompletionItem) string { return strings.ReplaceAll(it.Label, " ", "_") })
		want := strings.Fields(tc.want)
		if strings.Contains(tc.text, " a|") { // full matches first; the set is what matters
			slices.Sort(got)
			slices.Sort(want)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s\n got %q\nwant %q", tc.text, got, want)
		}
	}
}

// A value is written so that the server reads that value: ALL bare is a syntax
// error, DEFAULT bare another value, two words need quotes.
func TestCompletionSettingInserts(t *testing.T) {
	for _, tc := range []struct{ text, label, insert, detail string }{
		{"SET da|", "DateStyle", "DateStyle", "string"},
		{"SET \"da|", "DateStyle", `"DateStyle"`, "string"},
		{"SET \"tra|", "pg_stat.track", `"pg_stat"."track"`, "enum"},
		{"SET wor|", "work_mem", "work_mem", "integer, kB"},
		{"SET enable_sort = |", "on", "on", "value"},
		{"SET log_statement = |", "ddl", "ddl", "value"},
		{"SET log_statement = al|", "all", "'all'", "value"},
		{"SET verbosity = |", "default", "'default'", "value"},
		{"SET verbosity = |", "DEFAULT", "DEFAULT", "keyword"},
		{"SET transaction_isolation = r|", "repeatable read", "'repeatable read'", "value"},
		{"ALTER SYSTEM SET ssl_max = |", "''", "''", "value"},
		{"ALTER SYSTEM SET ssl_max = t|", "TLSv1.2", "'TLSv1.2'", "value"},
	} {
		items, _ := completeIn(t, settingsInventory(), tc.text)
		if it, ok := hasLabel(items, tc.label); !ok || it.Text != tc.insert || it.Detail != tc.detail {
			t.Errorf("%s: %q inserts %q (%s), want %q (%s); all %q", tc.text, tc.label, it.Text, it.Detail, tc.insert, tc.detail, itemRows(items))
		}
	}
	if got := settingNameText("ext.user"); got != `ext."user"` {
		t.Errorf("a reserved word in a name is written %s", got)
	}
	items, _ := completeIn(t, settingsInventory(), "SET work_mem|")
	if it, _ := hasLabel(items, "work_mem"); !it.Soft {
		t.Error("a parameter typed in full swallows Enter")
	}
}

// The parameters are waited for on their own: the catalog need not be there,
// and a failed read leaves the words.
func TestCompletionSettingsLoading(t *testing.T) {
	placeholder := func(it editor.CompletionItem) bool { return it.Placeholder }
	inv := &completionInventory{loading: true, settings: &completionSettings{loading: true}}
	for _, text := range []string{"SET |", "SHOW w|", "SET enable_sort = |"} {
		if items, _ := completeIn(t, inv, text); !slices.ContainsFunc(items, placeholder) {
			t.Errorf("%s = %q", text, itemRows(items))
		}
	}
	inv.settings = settingsInventory().settings
	if items, _ := completeIn(t, inv, "SET wor|"); !slices.Equal(itemRows(items), []string{"work_mem|integer, kB"}) {
		t.Errorf("without a catalog = %q", itemRows(items))
	}
	for _, s := range []*completionSettings{nil, {err: errors.New("refused")}} {
		inv.settings = s
		if items, _ := completeIn(t, inv, "SHOW al|"); !slices.Equal(itemRows(items), []string{"ALL|keyword"}) {
			t.Errorf("with no parameters = %q", itemRows(items))
		}
	}
}

// One entry per server identity, whatever the database; a disconnect of the
// connection it was read through drops it and its load.
func TestCompletionSettingsPurge(t *testing.T) {
	a := newTestApp()
	reader := &db.ServerConn{Opts: config.Connection{Host: "one"}}
	other := &db.ServerConn{Opts: config.Connection{Host: "two"}}
	s := a.completionSettingsFor(reader)
	if a.completionSettingsFor(reader) != s || a.completionSettingsFor(other) == s {
		t.Fatal("the entry is not the server's")
	}
	a.reloadSettings(reader)
	if s.loading {
		t.Fatal("a refresh read parameters nobody asked for")
	}
	s.sc = reader
	ctx, seq := s.load.Begin(context.Background())
	a.purgeCompletion(other)
	if ctx.Err() != nil || a.completionSettingsFor(reader) != s {
		t.Fatal("another server's disconnect dropped the entry")
	}
	a.purgeCompletion(reader)
	if ctx.Err() == nil || s.load.Done(seq) || a.completionSettingsFor(reader) == s {
		t.Fatal("the disconnect kept the entry or its load")
	}
}
