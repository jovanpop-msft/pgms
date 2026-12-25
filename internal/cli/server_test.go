package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgms/internal/cli/cmd"
)

// runServer runs argv over c and returns the exit and the JSON envelope.
func runServer(t *testing.T, c *contextFake, argv ...string) (int, map[string]any) {
	t.Helper()
	h := newQueryHarness(t)
	r := runTree(t, context.Background(), newCommandTree(c.deps(t, h)), append(argv, "-o", "json")...)
	return r.exit, envelope(t, r.stdout)
}

func warnings(env map[string]any) []string {
	return slicex.Map(env["warnings"].([]any), func(w any) string { return w.(string) })
}

// setRows is the first result set's rows, each as fmt prints it.
func setRows(t *testing.T, env map[string]any) []string {
	t.Helper()
	sets := env["resultSets"].([]any)
	return slicex.Map(sets[0].(map[string]any)["rows"].([]any), func(r any) string { return fmt.Sprint(r) })
}

func TestServerInfo(t *testing.T) {
	c := newContextFake()
	exit, env := runServer(t, c, "server", "info", "-p", "dev")
	if exit != 0 {
		t.Fatalf("exit %d: %v", exit, env)
	}
	data := env["data"].(map[string]any)
	for k, want := range map[string]any{
		"serverVersion": "PostgreSQL 18.1", "majorVersion": "18", "versionString": "18.1", "versionNum": "180001",
		"inRecovery": "false", "clusterName": "18/main", "maxConnections": "100",
		"startTime": "2026-12-01 08:00:00.000Z", "uptimeSeconds": "5400",
		"dataDirectory": nil, "configFile": nil, "hbaFile": nil,
	} {
		if data[k] != want {
			t.Errorf("%s = %v, want %v", k, data[k], want)
		}
	}
	if w := warnings(env); len(w) != 1 || !strings.Contains(w[0], "pg_read_all_settings") {
		t.Errorf("warnings %v, want the paths' one", w)
	}

	// A role that may read them: the paths, no warning.
	c.paths = []any{"/var/lib/pg", "/etc/pg/postgresql.conf", "/etc/pg/pg_hba.conf"}
	_, env = runServer(t, c, "server", "info", "-p", "dev")
	if data := env["data"].(map[string]any); data["hbaFile"] != "/etc/pg/pg_hba.conf" {
		t.Errorf("hbaFile = %v", data["hbaFile"])
	}
	if w := warnings(env); len(w) != 0 {
		t.Errorf("warnings %v", w)
	}
}

func newSettingsFake() *contextFake {
	c := newContextFake()
	c.settings = [][]any{
		settingRow("TimeZone", "UTC", "", "Client Connection Defaults", "configuration file", false),
		settingRow("application_name", "pgms", "", "Reporting and Logging", "client", false),
		settingRow("shared_buffers", "16384", "8kB", "Resource Usage / Memory", "configuration file", true),
		settingRow("work_mem", "4096", "kB", "Resource Usage / Memory", "default", false),
	}
	return c
}

func TestServerConfigList(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want []string // names
	}{
		{nil, []string{"TimeZone", "application_name", "shared_buffers", "work_mem"}},
		{[]string{"--name", "MEM"}, []string{"work_mem"}},
		{[]string{"--category", "memory"}, []string{"shared_buffers", "work_mem"}},
		// client and default are not the server's configuration.
		{[]string{"--non-default"}, []string{"TimeZone", "shared_buffers"}},
		{[]string{"--pending-restart"}, []string{"shared_buffers"}},
	} {
		exit, env := runServer(t, newSettingsFake(), append([]string{"server", "config", "list", "-p", "dev"}, tc.args...)...)
		if exit != 0 {
			t.Fatalf("%v: exit %d", tc.args, exit)
		}
		got := slicex.Map(env["resultSets"].([]any)[0].(map[string]any)["rows"].([]any), func(r any) string { return r.([]any)[0].(string) })
		if !slices.Equal(got, tc.want) {
			t.Errorf("%v: %v, want %v", tc.args, got, tc.want)
		}
		// app_reader holds pg_monitor's pg_read_all_stats, not pg_read_all_settings.
		if w := warnings(env); len(w) != 1 || !strings.Contains(w[0], "hidden") {
			t.Errorf("%v: warnings %v", tc.args, w)
		}
	}

	c := newSettingsFake()
	c.held = append(c.held, "pg_read_all_settings")
	_, env := runServer(t, c, "server", "config", "list", "-p", "dev", "--name", "shared")
	if w := warnings(env); len(w) != 0 {
		t.Errorf("warnings for a pg_read_all_settings member: %v", w)
	}
	want := "[shared_buffers 16384 8kB 1 configuration file sighup integer 0 100 true Resource Usage / Memory]"
	if got := setRows(t, env); len(got) != 1 || got[0] != want {
		t.Errorf("row %v\nwant %s", got, want)
	}
}

func TestServerConfigGet(t *testing.T) {
	// Matched as the server matches a name; named twice, shown once.
	exit, env := runServer(t, newSettingsFake(), "server", "config", "get", "timezone", "WORK_MEM", "TimeZone", "-p", "dev")
	if exit != 0 {
		t.Fatalf("exit %d: %v", exit, env)
	}
	got := setRows(t, env)
	want := []string{
		"[TimeZone UTC <nil> 1 configuration file sighup integer 0 100 false Client Connection Defaults UTC 0 to 100 " +
			"What TimeZone does. /etc/postgresql/18/main/postgresql.conf 42 false]",
		"[work_mem 4096 kB 1 default sighup integer 0 100 false Resource Usage / Memory 4096 0 to 100 (kB) " +
			"What work_mem does. <nil> <nil> false]",
	}
	if !slices.Equal(got, want) {
		t.Errorf("rows\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestServerConfigGetUnknown(t *testing.T) {
	exit, env := runServer(t, newSettingsFake(), "server", "config", "get", "work_mem", "buffers", "-p", "dev")
	if exit != 8 {
		t.Fatalf("exit %d, want 8", exit)
	}
	e := firstError(t, env)
	if e["code"] != "NOT_FOUND" || !strings.Contains(e["message"].(string), `"buffers"`) {
		t.Errorf("error %v", e)
	}
	if hint := e["hint"].(string); !strings.Contains(hint, "Did you mean shared_buffers?") ||
		!strings.Contains(hint, "pg_read_all_settings") {
		t.Errorf("hint %q", hint)
	}
}

// missing_permissions lists pg_read_all_settings and pg_monitor for a role
// known not to hold them, and nothing for one that does or whose
// capabilities are unknown.
func TestAgentContextMissingPermissions(t *testing.T) {
	rows := func(c *contextFake) [][]any {
		_, env := runContext(t, c, "agent", "context", "-p", "dev", "-o", "json")
		return contextSet(t, env, "missing_permissions")
	}
	got := rows(newContextFake())
	if len(got) != 3 || got[0][0] != "pg_read_all_settings (role)" || got[0][1] != "cluster" ||
		got[1][0] != "pg_monitor (role)" || got[1][2] != "server log" ||
		got[2][0] != "ADMIN OPTION on a role, or CREATEROLE" {
		t.Errorf("missing_permissions %v", got)
	}
	c := newContextFake()
	c.held = append(c.held, "pg_read_all_settings", "pg_monitor")
	c.admin = true
	if got := rows(c); len(got) != 0 {
		t.Errorf("held, still listed: %v", got)
	}
	c = newContextFake()
	c.capsErr = fmt.Errorf("boom")
	if got := rows(c); len(got) != 0 {
		t.Errorf("unprobed, listed: %v", got)
	}
}

// The database rows answer for --target-database, else the connection's: an
// owner whose privileges the role is known to lack, a CONNECT not held.
func TestAgentContextTargetDatabase(t *testing.T) {
	c := newContextFake()
	secret := databaseRow("secret", false, true)
	secret[2] = "readers" // a role app_reader is a member of
	c.dbRows = [][]any{databaseRow("postgres", false, true), secret}
	rows := func(argv ...string) (string, [][]any) {
		_, env := runContext(t, c, append([]string{"agent", "context", "-p", "dev", "-o", "json"}, argv...)...)
		return env["data"].(map[string]any)["targetDatabase"].(string), slices.DeleteFunc(contextSet(t, env, "missing_permissions"),
			func(r []any) bool { return r[1] == "cluster" })
	}
	if target, got := rows(); target != "postgres" || len(got) != 0 {
		t.Errorf("no target: %s, %v", target, got)
	}
	target, got := rows("--target-database", "secret")
	if target != "secret" || len(got) != 1 || got[0][0] != "CONNECT on the database" || got[0][1] != "database secret" {
		t.Errorf("secret: %s, %v", target, got)
	}
	c.unheld = true // the membership is not inherited
	if _, got = rows("--target-database", "secret"); len(got) != 2 || got[0][0] != "ownership of the database" {
		t.Errorf("not the owner: %v", got)
	}
	h := newQueryHarness(t)
	r := runTree(t, context.Background(), newCommandTree(c.deps(t, h)), "agent", "context", "-p", "dev", "--target-database", "Secret")
	if r.exit != 8 {
		t.Errorf("unknown database: exit %d, want 8", r.exit)
	}
}

// Every command missing_permissions names exists.
func TestAgentContextNamesOnlyCommands(t *testing.T) {
	tree := commandTree()
	for _, path := range cmd.PermissionNeedCommands() {
		if tree.Lookup(strings.Fields(path)) == nil {
			t.Errorf("missing_permissions names %q, which is not a command", path)
		}
	}
}
