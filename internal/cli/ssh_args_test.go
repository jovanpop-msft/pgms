package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/radix29/pgmo"

	"github.com/radix29/pgms/internal/cli/cmd"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/db/sshtest"
	"github.com/radix29/pgms/internal/dump"
)

// TestMain points os.UserConfigDir at a temp dir before any test runs: the
// profile commands read config.LoadMetadata directly, never the user's real
// configuration.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "pgms-cli-test")
	if err != nil {
		panic(err)
	}
	for _, env := range []string{"XDG_CONFIG_HOME", "HOME", "AppData"} {
		os.Setenv(env, dir)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// sshHome points os.UserConfigDir at a fresh temp dir on every OS.
func sshHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	for _, env := range []string{"XDG_CONFIG_HOME", "HOME", "AppData"} {
		t.Setenv(env, home)
	}
}

// saveSSH saves an authorized SSH profile, alias "" leaving it unnamed,
// whose bastion (127.0.0.1:1) refuses connections, with its passwords
// remembered.
func saveSSH(t *testing.T, alias string, auth config.SSHAuth) config.Connection {
	t.Helper()
	cfg := config.Load()
	conn := config.Connection{Host: "db.internal", Port: 5432, Database: "app", User: "alice", SSLMode: pgmo.SSLModeVerifyFull,
		SSH: &config.SSHSettings{Host: "127.0.0.1", Port: 1, User: "ops", Auth: auth}}
	var secret *config.SecretHolder
	if auth == config.SSHAuthPassword {
		secret = config.NewSecret(config.SecretSSHPassword, []byte("ssh-secret"), true)
	}
	c, err := cfg.AddSSH(conn, config.NewSecret(config.SecretDBPassword, []byte("db-secret"), true), secret)
	if err != nil {
		t.Fatalf("AddSSH: %v", err)
	}
	if err := cfg.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if alias != "" {
		cfg = config.Load()
		if err := cfg.SetProfile(c.Name, alias, config.AllowRead); err != nil {
			t.Fatal(err)
		}
		if err := cfg.Save(); err != nil {
			t.Fatalf("Save: %v", err)
		}
		c.Profile = alias
	}
	return c
}

// sshHarness runs the command line over the real configuration, counting
// the direct dials and client-tool calls it makes.
type sshHarness struct {
	dials, tools int
	loads        int // LoadConfig's: the only reader of a direct profile's seal
	env          map[string]string
	ctx          context.Context // the run's; Background when nil
}

func (h *sshHarness) deps() cmd.Deps {
	tool := func() { h.tools++ }
	load := func() (*config.Config, error) {
		h.loads++
		return config.LoadReadOnly()
	}
	return cmd.Deps{LoadConfig: load, OpenSession: cmd.OpenQuerySession, Maintain: cmd.RunMaintenance,
		Connect: func(context.Context, config.Connection, db.Role) (*db.ServerConn, error) {
			h.dials++
			return nil, context.Canceled
		},
		Tools: cmd.DumpTools{
			Find: func(context.Context, dump.Tool, string) (*dump.Client, error) {
				tool()
				return nil, context.Canceled
			},
			List: func(*dump.Client, context.Context, string) (*dump.Archive, error) {
				tool()
				return nil, context.Canceled
			},
		}}
}

func (h *sshHarness) run(t *testing.T, argv ...string) runResult {
	t.Helper()
	var stdout, stderr bytes.Buffer
	env := Env{Stdout: &stdout, Stderr: &stderr,
		Getenv:    func(k string) string { return h.env[k] },
		LookupEnv: func(k string) (string, bool) { v, ok := h.env[k]; return v, ok },
	}
	ctx := h.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	exit := run(ctx, newCommandTree(h.deps()), argv, env)
	return runResult{exit, stdout.String(), stderr.String()}
}

// wantSSHError checks r's exit code, its first error's code and reason,
// and that the message contains each of want.
func wantSSHError(t *testing.T, r runResult, exit int, code, reason string, want ...string) {
	t.Helper()
	e := firstError(t, envelope(t, r.stdout))
	if r.exit != exit || e["code"] != code || (e["reason"] != nil || reason != "") && e["reason"] != reason {
		t.Fatalf("exit %d, %v; want %d %s %q", r.exit, e, exit, code, reason)
	}
	for _, w := range want {
		if !strings.Contains(e["message"].(string), w) {
			t.Errorf("message %q lacks %q", e["message"], w)
		}
	}
}

// saveDirect saves a direct profile name.
func saveDirect(t *testing.T, name string) {
	t.Helper()
	cfg := config.Load()
	c := config.Connection{Host: "direct.example", Port: 5432, Database: "app", User: "alice"}
	cfg.AddOrUpdate(c)
	if err := cfg.SetProfile(c.GeneratedName(), name, config.AllowRead); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
}

// directLeg is a run whose output must stay HEAD's, recorded in
// testdata/egress_direct_head.json under "ssh_args/"+key from the commit
// S3c started from, with a direct profile "plain" (saveDirect).
type directLeg struct {
	key  string
	env  map[string]string
	argv []string
}

// directLegs are the direct, no-profile and not-found halves of the
// deferred-argument tests.
func directLegs() []directLeg {
	var legs []directLeg
	sels := []struct {
		name string
		argv []string
	}{{"direct", []string{"-p", "plain"}}, {"none", nil}, {"notfound", []string{"-p", "missing"}}}
	for _, s := range sels {
		for _, v := range []struct {
			name string
			env  map[string]string
			argv []string
		}{
			{"flag", nil, []string{"--sslmode", "bogus"}},
			{"env", map[string]string{"PGMS_SSLMODE": "bogus"}, nil},
			{"later_invalid", nil, []string{"--sslmode", "bogus", "--connect-timeout=x"}},
			{"with_port", nil, []string{"--sslmode", "bogus", "--port", "x"}},
			{"port_first", nil, []string{"--port", "x", "--sslmode", "bogus"}},
			{"port_empty", nil, []string{"--port="}},
			{"port_server_env", map[string]string{"PGMS_SERVER": ""}, []string{"--port="}},
		} {
			legs = append(legs, directLeg{s.name + "/" + v.name, v.env, slices.Concat([]string{"server", "info"}, s.argv, []string{"-o", "json"}, v.argv)})
		}
	}
	return append(legs,
		directLeg{"help/text", nil, []string{"server", "info", "--port=", "--help"}},
		directLeg{"help/json", nil, []string{"server", "info", "-o", "json", "--port=", "--help"}},
		directLeg{"parse_after/direct", nil, []string{"server", "info", "-p", "plain", "-o", "json", "--sslmode", "bogus", "--user=", "--connect-timeout=x"}})
}

// wantHead runs through h each direct leg whose key ends in one of names
// and wants HEAD's output.
func wantHead(t *testing.T, h *sshHarness, names ...string) {
	t.Helper()
	m, err := headOutputs()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, l := range directLegs() {
		if !slices.ContainsFunc(names, func(s string) bool { return l.key == s || strings.HasSuffix(l.key, "/"+s) }) {
			continue
		}
		n++
		want, ok := m["ssh_args/"+l.key]
		if !ok {
			t.Fatalf("no recorded output %q", l.key)
		}
		h.env = l.env
		if got := normalRun(h.run(t, l.argv...)); got != want {
			t.Errorf("%s: direct output differs from HEAD's\n got %+v\nwant %+v", l.key, got, want)
		}
	}
	h.env = nil
	if n == 0 {
		t.Fatalf("no leg %q", names)
	}
}

func TestCLIArgsRawPresence(t *testing.T) {
	sshHome(t)
	saveSSH(t, "tun", config.SSHAuthPassword)
	for _, c := range []struct {
		name string
		env  map[string]string
		argv []string
		want []string
	}{
		{"flags", nil, []string{"--server", "x", "--user", "u", "--sslrootcert", "c"}, []string{"--server, --user, --sslrootcert"}},
		{"empty variables", map[string]string{"PGMS_SERVER": "", "PGMS_SSLROOTCERT": ""}, nil, []string{"PGMS_SERVER, PGMS_SSLROOTCERT"}},
		{"flag and variable", map[string]string{"PGMS_USER": "u"}, []string{"--service", "s"}, []string{"--service, PGMS_USER"}},
		{"flag and its variable", map[string]string{"PGMS_USER": "u"}, []string{"--user", "u"}, []string{"--user, PGMS_USER"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := &sshHarness{env: c.env}
			r := h.run(t, append([]string{"server", "info", "-p", "tun", "-o", "json"}, c.argv...)...)
			wantSSHError(t, r, 2, "USAGE_ERROR", "", c.want...)
			if h.dials != 0 {
				t.Errorf("%d dials", h.dials)
			}
		})
	}
}

func TestCLISSHProfileOverridesRefusedByPresence(t *testing.T) {
	sshHome(t)
	saveSSH(t, "tun", config.SSHAuthPassword)
	h := &sshHarness{}
	// A valid value is refused as much as a wrong one.
	wantSSHError(t, h.run(t, "server", "info", "-p", "tun", "-o", "json", "--port", "5432"), 2, "USAGE_ERROR", "", "--port")
}

func TestCLIArgsDeferredPortConversion(t *testing.T) {
	sshHome(t)
	saveSSH(t, "tun", config.SSHAuthPassword)
	saveDirect(t, "plain")
	h := &sshHarness{}
	// The SSH refusal names --port; the conversion error is not reported.
	wantSSHError(t, h.run(t, "server", "info", "-p", "tun", "-o", "json", "--port", "abc"), 2, "USAGE_ERROR", "", "overridden: --port")
	// Held before -p is seen, too; a direct profile keeps the held error.
	wantSSHError(t, h.run(t, "server", "info", "--port", "x", "-p", "tun", "-o", "json"), 2, "USAGE_ERROR", "", "overridden: --port")
	wantSSHError(t, h.run(t, "server", "info", "--port", "x", "-p", "plain", "-o", "json"), 2, "USAGE_ERROR", "", `--port: "x" is not an integer`)
	h.env = map[string]string{"PGMS_SERVER": ""}
	r := h.run(t, "server", "info", "-p", "tun", "-o", "json", "--port=")
	wantSSHError(t, r, 2, "USAGE_ERROR", "", "overridden: --port, PGMS_SERVER")
	if n := len(envelope(t, r.stdout)["errors"].([]any)); n != 1 || strings.Contains(r.stdout, "not an integer") {
		t.Errorf("%d errors:\n%s", n, r.stdout)
	}
	h.env = nil
	// Step 2 before step 3 and step 5, and before any client tool.
	wantSSHError(t, h.run(t, "maint", "backup", "-p", "tun", "-o", "json", "--port=x", "--sslmode", "bogus"), 2, "USAGE_ERROR", "ssh-unsupported")
	if h.tools != 0 {
		t.Errorf("%d tool calls", h.tools)
	}
	wantHead(t, h, "port_empty", "port_server_env")
}

func TestCLIArgsDeferredTLSMixedFailures(t *testing.T) {
	sshHome(t)
	saveSSH(t, "tun", config.SSHAuthPassword)
	h := &sshHarness{}
	// Presence (step 3) wins over the TLS mode (step 5).
	wantSSHError(t, h.run(t, "server", "info", "-p", "tun", "-o", "json", "--sslmode", "bogus", "--server", "x"),
		2, "USAGE_ERROR", "", "--server")
	wantSSHError(t, h.run(t, "server", "info", "-p", "tun", "-o", "json", "--sslmode", "bogus"),
		2, "USAGE_ERROR", "", `--sslmode "bogus"`, "verify-full")
	h.env = map[string]string{"PGMS_SERVER": ""}
	wantSSHError(t, h.run(t, "server", "info", "-p", "tun", "-o", "json", "--sslmode", "bogus"), 2, "USAGE_ERROR", "", "overridden: PGMS_SERVER")
	h.env = map[string]string{"PGMS_SSLMODE": "bogus"}
	wantSSHError(t, h.run(t, "server", "info", "-p", "tun", "-o", "json"), 2, "USAGE_ERROR", "", `PGMS_SSLMODE "bogus"`, "verify-full")
	saveDirect(t, "plain")
	wantHead(t, h, "flag", "env", "later_invalid", "with_port", "port_first")
}

func TestCLISSHTLSOverride(t *testing.T) {
	sshHome(t)
	saveSSH(t, "tun", config.SSHAuthPassword)
	h := &sshHarness{env: map[string]string{"PGMS_SSLMODE": "require"}}
	wantSSHError(t, h.run(t, "server", "info", "-p", "tun", "-o", "json"), 2, "USAGE_ERROR", "", "PGMS_SSLMODE")
	// The flag is explicit, so it is the one checked.
	r := h.run(t, "server", "info", "-p", "tun", "-o", "json", "--sslmode", "verify-full")
	if e := firstError(t, envelope(t, r.stdout)); e["code"] == "USAGE_ERROR" {
		t.Errorf("verify-full refused: %v", e)
	}
	// Held behind a parse error, the variable is still the one checked.
	h.env = map[string]string{"PGMS_SSLMODE": "bogus"}
	wantSSHError(t, h.run(t, "server", "info", "-p", "tun", "-o", "json", "--connect-timeout=x"), 2, "USAGE_ERROR", "", `PGMS_SSLMODE "bogus"`)
	// An explicit flag still wins over the variable there: the parse error stands.
	h.env = map[string]string{"PGMS_SSLMODE": "require"}
	wantSSHError(t, h.run(t, "server", "info", "-p", "tun", "-o", "json", "--sslmode", "verify-full", "--connect-timeout=x"), 2, "USAGE_ERROR", "", "--connect-timeout")
	// Empty, it overrides nothing: the bastion is dialed.
	h.env = map[string]string{"PGMS_SSLMODE": ""}
	wantSSHError(t, h.run(t, "server", "info", "-p", "tun", "-o", "json"), 3, "CONNECTION_FAILED", "ssh-unreachable")
}

func TestCLIDeferredErrorBeforeHelp(t *testing.T) {
	sshHome(t)
	saveSSH(t, "tun", config.SSHAuthPassword)
	h := &sshHarness{}
	r := h.run(t, "server", "info", "-p", "tun", "-o", "json", "--port", "abc", "--help")
	wantSSHError(t, r, 2, "USAGE_ERROR", "", "--port")
	if strings.Contains(r.stdout+r.stderr, "Usage:") {
		t.Errorf("help shown:\n%s%s", r.stdout, r.stderr)
	}
	wantHead(t, h, "text", "json")
}

func TestCLIParseErrorAfterSSHProfile(t *testing.T) {
	sshHome(t)
	saveSSH(t, "tun", config.SSHAuthPassword)
	saveDirect(t, "plain")
	// Every seal broken: a step reading one would fail AUTH_FAILED.
	editSSHFile(t, func(r map[string]any) {
		r["route_auth"], r["password"], r["ssh_secret"] = r["password"], r["route_auth"], r["route_auth"]
	})
	t.Run("ssh", func(t *testing.T) {
		h := &sshHarness{}
		r := h.run(t, "server", "info", "-p", "tun", "-o", "json", "--sslmode", "bogus", "--user=", "--connect-timeout=x")
		wantSSHError(t, r, 2, "USAGE_ERROR", "", "overridden: --user")
		if strings.Contains(r.stdout+r.stderr, "Usage:") || h.loads != 0 {
			t.Errorf("help shown or %d direct loads:\n%s", h.loads, r.stdout)
		}
	})
	t.Run("direct", func(t *testing.T) {
		wantHead(t, &sshHarness{}, "parse_after/direct")
	})
	t.Run("after_error_flags", func(t *testing.T) {
		h := &sshHarness{}
		// --user= follows the error, and so does -p: neither is seen.
		for _, argv := range [][]string{
			{"server", "info", "-p", "tun", "-o", "json", "--connect-timeout=x", "--user="},
			{"server", "info", "-o", "json", "--connect-timeout=x", "-p", "tun", "--user="},
		} {
			wantSSHError(t, h.run(t, argv...), 2, "USAGE_ERROR", "", `--connect-timeout: "x" is not an integer`)
		}
		h.env = map[string]string{"PGMS_PROFILE": "tun", "PGMS_USER": ""}
		wantSSHError(t, h.run(t, "server", "info", "-o", "json", "--connect-timeout=x", "-p", "tun", "--user="),
			2, "USAGE_ERROR", "", "overridden: PGMS_USER")
		if h.loads != 0 {
			t.Errorf("%d direct loads", h.loads)
		}
	})
	// A command with no profile option ignores PGMS_PROFILE.
	t.Run("no_profile_option", func(t *testing.T) {
		h := &sshHarness{env: map[string]string{"PGMS_SSLROOTCERT": "x"}}
		argv := []string{"profile", "list", "--bogus", "-o", "json"}
		want := normalRun(h.run(t, argv...))
		h.env["PGMS_PROFILE"] = "tun"
		if got := normalRun(h.run(t, argv...)); got != want || !strings.Contains(got.Stdout, "--bogus") {
			t.Errorf("PGMS_PROFILE changed the output\n got %+v\nwant %+v", got, want)
		}
	})
	// profile test takes no -p: PGMS_PROFILE does not name its profile.
	t.Run("profile_test", func(t *testing.T) {
		h := &sshHarness{}
		argv := []string{"profile", "test", "plain", "-o", "json", "--sslmode", "bogus"}
		want := normalRun(h.run(t, argv...))
		h.env = map[string]string{"PGMS_PROFILE": "tun"}
		if got := normalRun(h.run(t, argv...)); got != want {
			t.Errorf("PGMS_PROFILE changed the output\n got %+v\nwant %+v", got, want)
		}
		h.env = map[string]string{"PGMS_PROFILE": "plain"}
		wantSSHError(t, h.run(t, "profile", "test", "tun", "-o", "json", "--sslmode", "bogus"), 2, "USAGE_ERROR", "", "verify-full")
	})
}

func TestCLITLSWarningStderr(t *testing.T) {
	stub := &sshtest.PGStub{Script: sshtest.PGFail}
	t.Cleanup(stub.Close)
	cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"}, func(tn *tunnel) { tn.serve = stub.Serve })
	h := &sshHarness{}
	// The saved prefer, on both paths, the attempt failing after the pin.
	for _, argv := range [][]string{{"profile", "test", "tun"}, {"server", "info", "-p", "tun"}} {
		r := h.run(t, append(argv, "-o", "json")...)
		if r.exit != 4 || strings.Count(r.stderr, "TLS mode prefer is below verify-full") != 1 {
			t.Errorf("%q: exit %d, stderr:\n%s", argv, r.exit, r.stderr)
		}
	}
	// The step-5 override is the effective mode.
	if r := h.run(t, "server", "info", "-p", "tun", "-o", "json", "--sslmode", "verify-full"); strings.Contains(r.stderr, "below verify-full") {
		t.Errorf("verify-full warned:\n%s", r.stderr)
	}
}

// pgService clears the PG* environment and makes service svc, body, of a
// fresh service file the ambient one.
func pgService(t *testing.T, body string) string {
	t.Helper()
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(strings.ToUpper(k), "PG") {
			t.Setenv(k, "")
			os.Unsetenv(k)
		}
	}
	path := filepath.Join(t.TempDir(), "pg_service.conf")
	if err := os.WriteFile(path, []byte("[svc]\n"+body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PGSERVICEFILE", path)
	t.Setenv("PGSERVICE", "svc")
	t.Cleanup(db.CloseServiceStubs)
	return path
}

// TestCLISSHPasswordSourcePinned: no saved database password, the pinned
// service entry holds one: profile test names the service file, read once.
func TestCLISSHPasswordSourcePinned(t *testing.T) {
	cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"})
	cfg := config.Load()
	p, err := cfg.ProfileByName("tun")
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetSSHSecret(p.RecordID, config.NewSecret(config.SecretDBPassword, nil, false)); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	file := pgService(t, "password=from-service\n")
	var stdout, stderr bytes.Buffer
	// The file garbled once pinned: a second read would fail the run.
	exit := run(context.Background(), newCommandTree((&sshHarness{}).deps()), []string{"profile", "test", "tun", "-o", "json"},
		Env{Stdout: &stdout, Stderr: garbleOnWarn{&stderr, file}, Getenv: os.Getenv, LookupEnv: os.LookupEnv})
	if exit != 0 {
		t.Fatalf("exit %d\n%s%s", exit, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), `"the service file"`) {
		t.Errorf("password source:\n%s", stdout.String())
	}
}

// TestCLISSHPasswordFileNotNamed: the SSH route resolves its password
// source from the pin, which holds no password file: a direct route's
// pre-pin resolution would name the matching one.
func TestCLISSHPasswordFileNotNamed(t *testing.T) {
	cliTunnel(t, &sshtest.Server{User: "ops", Password: "ssh-secret"})
	cfg := config.Load()
	p, err := cfg.ProfileByName("tun")
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetSSHSecret(p.RecordID, config.NewSecret(config.SecretDBPassword, nil, false)); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	passfile := filepath.Join(t.TempDir(), "pgpass")
	if err := os.WriteFile(passfile, []byte("*:*:*:*:from-passfile\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PGPASSFILE", passfile)
	t.Setenv("PGPASSWORD", "")
	r := (&sshHarness{}).run(t, "profile", "test", "tun", "-o", "json")
	if data, _ := envelope(t, r.stdout)["data"].(map[string]any); r.exit != 0 || data["passwordSource"] != "none" {
		t.Errorf("exit %d, password source:\n%s", r.exit, r.stdout)
	}
}

// garbleOnWarn is stderr that garbles file at the TLS warning, which the
// pin precedes and every dial follows.
type garbleOnWarn struct {
	w    *bytes.Buffer
	file string
}

func (g garbleOnWarn) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("below verify-full")) {
		_ = os.WriteFile(g.file, []byte("not [ a service file"), 0o600)
	}
	return g.w.Write(p)
}

// headRun is a recorded run, normalized as normalRun does.
type headRun struct {
	Exit   int    `json:"exit"`
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
}

var headOutputs = sync.OnceValues(func() (map[string]headRun, error) {
	data, err := os.ReadFile(filepath.Join("testdata", "ssh_args_direct_head.json"))
	if err != nil {
		return nil, err
	}
	var m map[string]headRun
	return m, json.Unmarshal(data, &m)
})

// durationMs is the one field two runs of a command differ in.
var durationMs = regexp.MustCompile(`("durationMs": ?|"latencyMs": ?"?|DURATION_MS: |LATENCY_MS: )\d+`)

// tempPaths is a path under the temporary directory, raw or JSON-escaped,
// up to its base name.
var tempPaths = sync.OnceValue(func() []*regexp.Regexp {
	tmp := os.TempDir()
	var out []*regexp.Regexp
	for _, p := range []string{tmp, strings.ReplaceAll(tmp, `\`, `\\`)} {
		out = append(out, regexp.MustCompile(regexp.QuoteMeta(p)+`[^"\s]*?([\w.-]+)(["\s:]|$)`))
	}
	return out
})

// normalRun is r as recorded: durations zeroed, line ends LF (the embedded
// guide's follow the checkout), temporary paths <tmp>/base.
func normalRun(r runResult) headRun {
	norm := func(s string) string {
		s = strings.ReplaceAll(durationMs.ReplaceAllString(s, "${1}0"), "\r\n", "\n")
		for _, re := range tempPaths() {
			s = re.ReplaceAllString(s, "<tmp>/$1$2")
		}
		return s
	}
	return headRun{r.exit, norm(r.stdout), norm(r.stderr)}
}
