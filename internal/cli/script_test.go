package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
)

// TestScriptObjectRefusals: a verb the kind lacks, a name that is not one
// object, and an unknown --as value are refused after the name resolves and
// before any scripting read — the fake answers only the search, so a
// scripting read would fail the test as unanswered.
func TestScriptObjectRefusals(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		exit int
		want string
	}{
		{[]string{"app.seq", "--as", "alter"}, 2, "--as alter: a sequence offers create, drop, drop-and-create"},
		{[]string{"app.seq", "--as", "vacuum"}, 2, "a sequence offers create, drop, drop-and-create"},
		{[]string{"audit ON app.lines", "--as", "select"}, 2, "a trigger offers create, alter, drop, drop-and-create"},
		{[]string{"app.seq", "--as", "rebuild"}, 2, `"rebuild"`},
		// cluster is an index's verb, and script object names no index.
		{[]string{"app.seq", "--as", "cluster"}, 2, `"cluster"`},
		{[]string{"total"}, 2, "names 2 objects"},
		{[]string{"app.nope"}, 8, "no object app.nope"},
	} {
		exit, env := runServer(t, newObjectFake(), append([]string{"script", "object"}, append(tc.argv, "-p", "dev")...)...)
		if exit != tc.exit {
			t.Errorf("%v: exit %d, want %d: %v", tc.argv, exit, tc.exit, env)
			continue
		}
		if e := firstError(t, env); !strings.Contains(e["message"].(string), tc.want) {
			t.Errorf("%v: %v, want %q", tc.argv, e, tc.want)
		}
	}
}

// TestScriptRefusedBeforeConnecting: the option combinations script cannot
// honour, and an existing --script-file without --force, are usage errors
// before any connection.
func TestScriptRefusedBeforeConnecting(t *testing.T) {
	existing := filepath.Join(t.TempDir(), "x.sql")
	if err := os.WriteFile(existing, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{[]string{"db", "app", "--include-permissions"}, "--include-permissions needs --objects"},
		{[]string{"db", "app", "--objects", "--as", "drop"}, "--objects scripts CREATE only"},
		{[]string{"db", "app", "--as", "alter"}, "create, drop, drop-and-create"},
		{[]string{"object", "app.seq", "--script-file", existing}, "the file exists"},
		{[]string{"object", "app.seq", "--force"}, "--force: only with --out-file or --script-file"},
	} {
		h := newQueryHarness(t)
		d := h.deps(t)
		dialled := 0
		d.Connect = func(context.Context, config.Connection, db.Role) (*db.ServerConn, error) {
			dialled++
			return nil, context.Canceled
		}
		r := runTree(t, context.Background(), newCommandTree(d),
			append(append([]string{"script"}, tc.argv...), "-p", "dev", "-o", "json")...)
		if r.exit != 2 || dialled != 0 || !strings.Contains(r.stdout+r.stderr, tc.want) {
			t.Errorf("%v: exit %d, dialled %d, want 2 and %q\n%s%s", tc.argv, r.exit, dialled, tc.want, r.stdout, r.stderr)
		}
	}
	if got, _ := os.ReadFile(existing); string(got) != "keep" {
		t.Errorf("the existing file was written: %q", got)
	}
}

// TestScriptHelpDefaults: the script group's help promises IF EXISTS on DROP
// only if the default options Script As writes with ask for it.
func TestScriptHelpDefaults(t *testing.T) {
	r := runMain(t, "help", "script")
	if r.exit != 0 || !strings.Contains(r.stdout, "default options (schema-qualified names, ") {
		t.Fatalf("help script: exit %d\n%s", r.exit, r.stdout)
	}
	if got, want := strings.Contains(r.stdout, "IF EXISTS"), pgmo.DefaultScriptOptions().IfExists; got != want {
		t.Errorf("help script names IF EXISTS: %v, the default options write it: %v\n%s", got, want, r.stdout)
	}
}
