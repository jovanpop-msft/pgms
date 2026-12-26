package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/radix29/gokit/secret"
)

// newSSH is sshConn as a fresh draft (no id, no name) to DB host host.
func newSSH(host string) Connection {
	c := *sshConn()
	c.Name, c.RecordID, c.Host = "", "", host
	return c
}

// directConn is a direct connection to host.
func directConn(host string) Connection {
	return Connection{Host: host, Port: 5432, Database: "d", User: "u"}
}

// remembered is a secret the Remember box keeps.
func remembered(kind SecretKind, v string) *SecretHolder {
	return NewSecret(kind, []byte(v), true)
}

func mustSave(t *testing.T, c *Config) {
	t.Helper()
	if err := c.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
}

func mustAddSSH(t *testing.T, c *Config, conn Connection, db, ssh *SecretHolder) Connection {
	t.Helper()
	got, err := c.AddSSH(conn, db, ssh)
	if err != nil {
		t.Fatalf("AddSSH: %v", err)
	}
	return got
}

// scratchHome is scratchConfigDir for a helper process: the config home to
// pass it, and the config directory inside.
func scratchHome(t *testing.T) (home, dir string) {
	dir = scratchConfigDir(t)
	return os.Getenv(configHomeEnv[len(configHomeEnv)-1]), dir
}

// setSSHNow fixes the clock insert and touch stamp.
func setSSHNow(t *testing.T, at time.Time) {
	old := sshNow
	sshNow = func() time.Time { return at }
	t.Cleanup(func() { sshNow = old })
}

func setAliasDeadline(t *testing.T, d time.Duration) {
	old := aliasLockDeadline
	aliasLockDeadline = d
	t.Cleanup(func() { aliasLockDeadline = old })
}

// countOpens counts every SSH seal opened from now on.
func countOpens(t *testing.T) *int {
	n, old := new(int), openSSHSeal
	openSSHSeal = func(key []byte, s string, aad []byte) (string, bool) {
		*n++
		return old(key, s, aad)
	}
	t.Cleanup(func() { openSSHSeal = old })
	return n
}

// fileText is path's content, "" when absent.
func fileText(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

// sshFileOf decodes dir's ssh_connections.json.
func sshFileOf(t *testing.T, dir string) sshFile {
	t.Helper()
	var sf sshFile
	if err := json.Unmarshal([]byte(fileText(filepath.Join(dir, sshFileName))), &sf); err != nil {
		t.Fatalf("ssh_connections.json: %v", err)
	}
	return sf
}

// recordOf is record id of dir's SSH file.
func recordOf(t *testing.T, dir, id string) sshRecord {
	t.Helper()
	for _, r := range sshFileOf(t, dir).Connections {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("record %s not in the file", id)
	return sshRecord{}
}

// publishSSH replaces dir's SSH file with data through the policy.
func publishSSH(t *testing.T, dir, data string) {
	t.Helper()
	p, err := OpenPrivateDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if err := p.Publish(sshFileName, []byte(data)); err != nil {
		t.Fatal(err)
	}
}

// sshEntries is c's SSH profiles in list order.
func sshEntries(c *Config) []Connection {
	return slices.DeleteFunc(slices.Clone(c.Connections), func(e Connection) bool { return e.SSH == nil })
}

// opened authorizes record id as Load finds it and opens its secrets.
func opened(t *testing.T, dir, id string) (db, ssh string) {
	t.Helper()
	cfg := Load()
	i := slices.IndexFunc(cfg.Connections, func(e Connection) bool { return e.RecordID == id })
	if i < 0 {
		t.Fatalf("record %s not loaded", id)
	}
	s, _ := cfg.SSHSealsOf(id)
	key, err := secret.ReadKey(filepath.Join(dir, keyFileName))
	if err != nil {
		t.Fatal(err)
	}
	dbh, sshh, st := OpenCredentials(key, &cfg.Connections[i], s)
	if st != SSHStateValid && st != SSHStateNoSecretSaved {
		t.Fatalf("record %s: %q", id, st)
	}
	if dbh != nil {
		db = string(dbh.Value())
	}
	if sshh != nil {
		ssh = string(sshh.Value())
	}
	return db, ssh
}

func TestSSHProfilesSeparateFile(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	cfg.AddOrUpdate(directConn("direct.example"))
	conn := mustAddSSH(t, cfg, newSSH("db.internal"), remembered(SecretDBPassword, "dbpw"), remembered(SecretSSHPassword, "sshpw"))
	if conn.RecordID == "" || conn.SSH == nil || len(cfg.Connections) != 2 {
		t.Fatalf("AddSSH = %+v; list %d", conn, len(cfg.Connections))
	}
	mustSave(t, cfg)

	direct := fileText(filepath.Join(dir, "config.json"))
	for _, leak := range []string{"bastion", "jump", conn.RecordID, "db.internal", "route_auth"} {
		if strings.Contains(direct, leak) {
			t.Errorf("config.json holds %q: %s", leak, direct)
		}
	}
	raw := fileText(filepath.Join(dir, sshFileName))
	if strings.Contains(raw, "dbpw") || strings.Contains(raw, "sshpw") {
		t.Fatal("ssh_connections.json holds a plaintext secret")
	}
	sf := sshFileOf(t, dir)
	if sf.Version != 1 || len(sf.Connections) != 1 {
		t.Fatalf("file %+v", sf)
	}
	r := sf.Connections[0]
	if r.ID != conn.RecordID || r.RouteAuth == "" || r.Password == "" || r.SSHSecret == "" ||
		r.PasswordRev != 1 || r.SSHSecretRev != 1 || !r.RememberPassword || !r.RememberSSHSecret || r.lastUsed().IsZero() {
		t.Fatalf("record %+v", r)
	}

	again := Load()
	ssh := sshEntries(again)
	if len(ssh) != 1 || len(again.Connections) != 2 || ssh[0].RecordID != conn.RecordID || ssh[0].SSHState != "" {
		t.Fatalf("loaded %+v", again.Connections)
	}
	if db, s := opened(t, dir, conn.RecordID); db != "dbpw" || s != "sshpw" {
		t.Fatalf("opened %q, %q", db, s)
	}
}

func TestSSHProfilesUnifiedList(t *testing.T) {
	scratchConfigDir(t)
	cfg := Load()
	cfg.AddOrUpdate(directConn("d1"))
	cfg.AddOrUpdate(directConn("d2"))
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	setSSHNow(t, t0)
	a := mustAddSSH(t, cfg, newSSH("a.internal"), nil, nil)
	setSSHNow(t, t0.Add(2*time.Hour))
	b := mustAddSSH(t, cfg, newSSH("b.internal"), nil, nil)
	setSSHNow(t, t0.Add(3*time.Hour))
	cfg.TouchSSH(a.RecordID)
	mustSave(t, cfg)

	again := Load()
	var hosts []string
	for _, e := range again.Connections {
		hosts = append(hosts, e.Host)
	}
	if want := []string{"d1", "d2", "b.internal", "a.internal"}; !slices.Equal(hosts, want) {
		t.Fatalf("list %v, want %v (direct by list order, then SSH by last_used)", hosts, want)
	}
	if got := again.MatchByHost("")[0]; got.RecordID != a.RecordID {
		t.Fatalf("most recent %+v", got)
	}
	if b.Name != "b.internal,5432,sales,app via jump@bastion.example.com" {
		t.Fatalf("generated name %q", b.Name)
	}
}

func TestSSHProfileNeverTouchesDirectRecord(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	d := directConn("direct.example")
	d.Password, d.RememberPassword = "pw", true
	cfg.AddOrUpdate(d)
	if err := cfg.SetProfile(d.GeneratedName(), "direct", AllowRead); err != nil {
		t.Fatal(err)
	}
	mustSave(t, cfg)
	path := filepath.Join(dir, "config.json")
	before := fileText(path)

	cfg = Load()
	conn := mustAddSSH(t, cfg, newSSH("db.internal"), remembered(SecretDBPassword, "dbpw"), nil)
	steps := []func(){
		func() {},
		func() { cfg.AddOrUpdate(conn) },
		func() {
			if err := cfg.SetProfile(conn.Name, "tunnel", AllowRead); err != nil {
				t.Fatal(err)
			}
		},
		func() { cfg.SetSSHFields(conn.RecordID, "renamed", "otherdb") },
		func() { cfg.SetSSHSecret(conn.RecordID, NewSecret(SecretDBPassword, nil, false)) },
		func() { cfg.DeleteSSH(conn.RecordID) },
	}
	for i, step := range steps {
		step()
		mustSave(t, cfg)
		if got := fileText(path); got != before {
			t.Fatalf("step %d rewrote config.json:\n%s\nwas\n%s", i, got, before)
		}
	}
	if len(sshFileOf(t, dir).Connections) != 0 || len(cfg.Connections) != 1 {
		t.Fatalf("after delete: %+v", cfg.Connections)
	}
}

func TestSSHProfileFileFutureVersion(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	cfg.AddOrUpdate(directConn("direct.example"))
	conn := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
	mustSave(t, cfg)
	stale := Load()
	stale.TouchSSH(conn.RecordID)

	publishSSH(t, dir, `{"version":2,"connections":[{"id":"x"}]}`)
	cfgPath, sshPath := filepath.Join(dir, "config.json"), filepath.Join(dir, sshFileName)
	cfgBefore, sshBefore := fileText(cfgPath), fileText(sshPath)

	again := Load()
	var ve *SSHFileVersionError
	if !errors.As(again.SSHError(), &ve) || ve.Version != 2 {
		t.Fatalf("SSHError = %v", again.SSHError())
	}
	if len(again.Connections) != 1 || again.Connections[0].Host != "direct.example" {
		t.Fatalf("loaded %+v; want the direct profile alone", again.Connections)
	}
	if _, err := again.AddSSH(newSSH("other"), nil, nil); !errors.As(err, &ve) {
		t.Fatalf("AddSSH = %v", err)
	}
	if err := stale.Save(); !errors.As(err, &ve) {
		t.Fatalf("stale save = %v", err)
	}
	if fileText(cfgPath) != cfgBefore || fileText(sshPath) != sshBefore {
		t.Fatal("a refused SSH save rewrote a file")
	}
	md, err := LoadMetadata()
	if err != nil || !errors.As(md.SSHError(), &ve) || len(md.Connections) != 1 {
		t.Fatalf("LoadMetadata = %+v, %v", md.Connections, err)
	}
}

func TestRememberClearNotRestoredByStaleSave(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	conn := mustAddSSH(t, cfg, newSSH("db.internal"), remembered(SecretDBPassword, "dbpw"), nil)
	mustSave(t, cfg)
	a, b := Load(), Load()
	if err := b.SetSSHSecret(conn.RecordID, NewSecret(SecretDBPassword, nil, false)); err != nil {
		t.Fatal(err)
	}
	mustSave(t, b)
	setSSHNow(t, time.Now().Add(time.Hour))
	a.TouchSSH(conn.RecordID)
	a.SetSSHSecret(conn.RecordID, remembered(SecretDBPassword, "stale"))
	mustSave(t, a)
	r := recordOf(t, dir, conn.RecordID)
	if r.Password != "" || r.RememberPassword || r.PasswordRev != 2 {
		t.Fatalf("a stale save restored the cleared password: %+v", r)
	}
	if r.lastUsed().Before(time.Now().Add(30 * time.Minute)) {
		t.Fatalf("the reconnect was lost: last_used %s", r.LastUsed)
	}
}

func TestSSHReplayByRecordID(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	x := mustAddSSH(t, cfg, newSSH("x.internal"), remembered(SecretDBPassword, "xpw"), remembered(SecretSSHPassword, "xssh"))
	y := mustAddSSH(t, cfg, newSSH("y.internal"), nil, nil)
	mustSave(t, cfg)
	before := recordOf(t, dir, x.RecordID)

	a, b := Load(), Load()
	if err := b.SetSSHFields(x.RecordID, "renamed", "otherdb"); err != nil {
		t.Fatal(err)
	}
	mustSave(t, b)
	later := time.Now().Add(time.Hour).Truncate(time.Second)
	setSSHNow(t, later)
	a.AddOrUpdate(sshEntries(a)[0]) // a reconnect from a's stale snapshot
	mustSave(t, a)
	r := recordOf(t, dir, x.RecordID)
	if r.Name != "renamed" || r.Database != "otherdb" || !r.lastUsed().Equal(later) {
		t.Fatalf("record %+v: want b's fields and a's last_used", r)
	}
	if r.RouteAuth != before.RouteAuth || r.Password != before.Password || r.SSHSecret != before.SSHSecret ||
		r.PasswordRev != 1 || r.SSHSecretRev != 1 {
		t.Fatal("a touch changed a seal")
	}

	b.DeleteSSH(y.RecordID)
	mustSave(t, b)
	a.TouchSSH(y.RecordID)
	mustSave(t, a)
	if recs := sshFileOf(t, dir).Connections; len(recs) != 1 || recs[0].ID != x.RecordID {
		t.Fatalf("a touch of a deleted record revived it: %+v", recs)
	}
	if len(a.Connections) != 1 || a.Connections[0].Name != "renamed" {
		t.Fatalf("a after save: %+v", a.Connections)
	}
}

func TestSSHReplaySetClearOrdersAcrossProcesses(t *testing.T) {
	for _, helperOp := range []string{"set", "clear"} {
		t.Run(helperOp+"_stale", func(t *testing.T) {
			home, dir := scratchHome(t)
			cfg := Load()
			conn := mustAddSSH(t, cfg, newSSH("db.internal"), remembered(SecretDBPassword, "first"), nil)
			mustSave(t, cfg)

			cmd, r := startHelper(t, "sshop", home, helperOp)
			if line := helperLine(t, cmd, r, "helper never queued"); line != "queued <nil>" {
				t.Fatalf("helper: %q", line)
			}
			b := Load()
			if helperOp == "set" {
				b.SetSSHSecret(conn.RecordID, NewSecret(SecretDBPassword, nil, false))
			} else {
				b.SetSSHSecret(conn.RecordID, remembered(SecretDBPassword, "from-parent"))
			}
			mustSave(t, b)
			os.WriteFile(filepath.Join(home, "go"), nil, 0o600)
			if line := helperLine(t, cmd, r, "helper never saved"); line != "saved <nil>" {
				t.Fatalf("helper: %q", line)
			}

			rec := recordOf(t, dir, conn.RecordID)
			if rec.PasswordRev != 2 {
				t.Fatalf("password_rev %d, want 2: the stale op must be discarded", rec.PasswordRev)
			}
			db, _ := opened(t, dir, conn.RecordID)
			switch {
			case helperOp == "set" && (db != "" || rec.RememberPassword):
				t.Fatalf("a stale set undid the clear: %q, remember %v", db, rec.RememberPassword)
			case helperOp == "clear" && (db != "from-parent" || !rec.RememberPassword):
				t.Fatalf("a stale clear undid the set: %q, remember %v", db, rec.RememberPassword)
			}
		})
	}
}

func TestSSHGeneratedNameCollision(t *testing.T) {
	scratchConfigDir(t)
	cfg := Load()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	setSSHNow(t, t0)
	a := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
	edited := newSSH("db.internal")
	edited.SSLMode = "require" // a TLS edit: a new record, the same name
	setSSHNow(t, t0.Add(time.Hour))
	b := mustAddSSH(t, cfg, edited, nil, nil)
	if a.Name != b.Name || a.RecordID == b.RecordID {
		t.Fatalf("names %q, %q; ids %s, %s", a.Name, b.Name, a.RecordID, b.RecordID)
	}
	mustSave(t, cfg)

	again := Load()
	if len(sshEntries(again)) != 2 {
		t.Fatalf("loaded %+v", again.Connections)
	}
	if got, err := again.ProfileByName(a.Name); err != nil || got.RecordID != b.RecordID {
		t.Fatalf("lookup = %s, %v; want the latest used", got.RecordID, err)
	}
	setSSHNow(t, t0.Add(2*time.Hour))
	again.TouchSSH(a.RecordID)
	if got, _ := again.ProfileByName(a.Name); got.RecordID != a.RecordID {
		t.Fatalf("after touching a, lookup = %s", got.RecordID)
	}
	// The name path acts on the record the lookup picks, and on it alone.
	if err := again.SetProfile(a.Name, "coll", AllowRead); err != nil {
		t.Fatal(err)
	}
	if err := again.SetSSHProfile(b.RecordID, "byid", AllowRead); err != nil {
		t.Fatal(err)
	}
	aliases := map[string]string{}
	for _, e := range sshEntries(again) {
		aliases[e.RecordID] = e.Profile
	}
	if aliases[a.RecordID] != "coll" || aliases[b.RecordID] != "byid" {
		t.Fatalf("aliases %v", aliases)
	}
	if !again.RemoveConnection(a.Name) {
		t.Fatal("nothing removed")
	}
	if e := sshEntries(again); len(e) != 1 || e[0].RecordID != b.RecordID {
		t.Fatalf("after removing %s: %+v", a.RecordID, e)
	}
}

func TestSSHProfilesConcurrentRenameReconnect(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	conn := mustAddSSH(t, cfg, newSSH("db.internal"), remembered(SecretDBPassword, "pw"), nil)
	mustSave(t, cfg)
	before := recordOf(t, dir, conn.RecordID)
	for range 5 {
		a, b := Load(), Load()
		if err := a.SetProfile(conn.Name, "orders", AllowRead); err != nil {
			t.Fatal(err)
		}
		b.AddOrUpdate(sshEntries(b)[0])
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, c := range []*Config{a, b} {
			wg.Go(func() { errs[i] = c.Save() })
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
	}
	r := recordOf(t, dir, conn.RecordID)
	if r.Profile != "orders" || r.MaxAllow != AllowRead || r.Password != before.Password || r.RouteAuth != before.RouteAuth {
		t.Fatalf("record %+v: a rename or a reconnect was lost", r)
	}
	if got, err := Load().ProfileByName("ORDERS"); err != nil || got.RecordID != conn.RecordID {
		t.Fatalf("lookup %+v, %v", got, err)
	}
}

func TestSSHSaveRefusesLegacySealWithoutKey(t *testing.T) {
	dir := scratchConfigDir(t)
	os.MkdirAll(dir, 0o700)
	path, keyPath := filepath.Join(dir, "config.json"), filepath.Join(dir, keyFileName)
	legacy := `{"connections":[{"name":"x","host":"h","port":5432,"database":"d","user":"u","password":"v1:AAAA","remember_password":true}]}`
	os.WriteFile(path, []byte(legacy), 0o600)
	cfg := Load()
	os.Remove(keyPath) // Load creates one beside config.json alone
	mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
	err := cfg.Save()
	var km *KeyMissingError
	if !errors.As(err, &km) || !strings.HasSuffix(km.Path, keyFileName) {
		t.Fatalf("Save = %v, want *KeyMissingError naming %s", err, keyFileName)
	}
	if exists(keyPath) || exists(filepath.Join(dir, sshFileName)) {
		t.Fatalf("directory holds %v", dirNames(dir))
	}
	if fileText(path) != legacy {
		t.Fatal("config.json rewritten")
	}
}

func TestNoCredentialSealOpenedAtEntryPoints(t *testing.T) {
	t.Run("metadata", func(t *testing.T) {
		dir := scratchConfigDir(t)
		cfg := Load()
		d := directConn("direct.example")
		d.Password, d.RememberPassword = "pw", true
		cfg.AddOrUpdate(d)
		cfg.SetProfile(d.GeneratedName(), "direct", AllowRead)
		c := newSSH("db.internal")
		c.Profile, c.MaxAllow = "tunnel", AllowRead
		mustAddSSH(t, cfg, c, remembered(SecretDBPassword, "dbpw"), remembered(SecretSSHPassword, "sshpw"))
		mustSave(t, cfg)
		names := dirNames(dir)

		opens := countOpens(t)
		md, err := LoadMetadata()
		if err != nil {
			t.Fatal(err)
		}
		tunnel, err := md.ProfileByName("tunnel")
		if err != nil || tunnel.SSH == nil || tunnel.SSHState != "" {
			t.Fatalf("tunnel = %+v, %v", tunnel, err)
		}
		direct, err := md.ProfileByName("direct")
		if err != nil || !direct.PasswordUnreadable() {
			t.Fatalf("direct = %+v, %v; want its password still sealed", direct, err)
		}
		if *opens != 0 {
			t.Fatalf("the metadata load opened %d seals", *opens)
		}
		if err := md.Save(); err == nil {
			t.Fatal("a metadata config saved")
		}
		if got := dirNames(dir); !slices.Equal(got, names) {
			t.Fatalf("directory %v, was %v", got, names)
		}
	})
}

// Legs of tests in ssh_seal_test.go, ssh_route_test.go and ssh_secret_test.go
// through the real Load and Save.

func sshLoadOpensNoSeal(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	conn := mustAddSSH(t, cfg, newSSH("db.internal"), remembered(SecretDBPassword, "dbpw"), remembered(SecretSSHPassword, "sshpw"))
	mustSave(t, cfg)
	opens := countOpens(t)
	again := Load()
	if *opens != 0 {
		t.Fatalf("Load opened %d seals", *opens)
	}
	c := sshEntries(again)[0]
	if c.SSHState != "" {
		t.Fatalf("state %q before authorization", c.SSHState)
	}
	s, _ := again.SSHSealsOf(conn.RecordID)
	key, _ := secret.ReadKey(filepath.Join(dir, keyFileName))
	if st := AuthorizeRoute(key, &c, s); st != SSHStateValid || *opens != 1 {
		t.Fatalf("AuthorizeRoute = %q after %d opens; want route_auth alone", st, *opens)
	}
}

func sshFirstSaveCreatesKey(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	if exists(filepath.Join(dir, keyFileName)) {
		t.Fatal("Load created a key")
	}
	conn := mustAddSSH(t, cfg, newSSH("db.internal"), remembered(SecretDBPassword, "dbpw"), nil)
	mustSave(t, cfg)
	if key, err := secret.ReadKey(filepath.Join(dir, keyFileName)); err != nil || len(key) != secret.KeySize {
		t.Fatalf("key %x, %v", key, err)
	}
	if exists(filepath.Join(dir, "config.json")) {
		t.Fatal("an SSH save wrote config.json")
	}
	if db, _ := opened(t, dir, conn.RecordID); db != "dbpw" {
		t.Fatalf("opened %q", db)
	}
}

func sshConcurrentFirstSaves(t *testing.T) {
	home, dir := scratchHome(t)
	os.MkdirAll(dir, 0o700)
	jobs := []struct{ job, dir, arg string }{
		{"sshsave", home, "db0"}, {"legacykey", dir, ""}, {"sshsave", home, "db1"},
		{"sshsave", home, "db2"}, {"legacykey", dir, ""}, {"sshsave", home, "db3"},
	}
	var lines []func() string
	for _, j := range jobs {
		cmd, r := startHelper(t, j.job, j.dir, j.arg)
		lines = append(lines, func() string { return helperLine(t, cmd, r, j.job+" helper never answered") })
	}
	var keys []string
	for i, line := range lines {
		hexKey, errText, _ := strings.Cut(line(), " ")
		if errText != "<nil>" || len(hexKey) != 2*secret.KeySize {
			t.Fatalf("%s: key %q, error %s", jobs[i].job, hexKey, errText)
		}
		keys = append(keys, hexKey)
	}
	for _, k := range keys {
		if k != keys[0] {
			t.Fatalf("helpers ended with different keys: %v", keys)
		}
	}
	recs := sshFileOf(t, dir).Connections
	if len(recs) != 4 {
		t.Fatalf("%d records, want 4", len(recs))
	}
	for _, r := range recs {
		if db, _ := opened(t, dir, r.ID); db != "pw-"+r.Host {
			t.Fatalf("record %s opened %q", r.Host, db)
		}
	}
}

func sshMissingKeyLoad(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	cfg.AddOrUpdate(directConn("direct.example"))
	conn := mustAddSSH(t, cfg, newSSH("db.internal"), remembered(SecretDBPassword, "dbpw"), nil)
	mustSave(t, cfg)
	keyFile := filepath.Join(dir, keyFileName)
	os.Remove(keyFile)

	again := Load()
	if c := sshEntries(again)[0]; c.SSHState != SSHStateNotAuthorized {
		t.Fatalf("state %q, want route-not-authorized", c.SSHState)
	}
	var km *KeyMissingError
	again.SetSSHSecret(conn.RecordID, remembered(SecretDBPassword, "new"))
	if err := again.Save(); !errors.As(err, &km) {
		t.Fatalf("Save = %v, want *KeyMissingError", err)
	}
	fresh := Load()
	mustAddSSH(t, fresh, newSSH("other"), nil, nil)
	if err := fresh.Save(); !errors.As(err, &km) {
		t.Fatalf("insert Save = %v, want *KeyMissingError", err)
	}
	direct := Load()
	direct.AddOrUpdate(directConn("other.example"))
	if err := direct.Save(); err != nil {
		t.Fatalf("direct Save = %v", err)
	}
	if exists(keyFile) {
		t.Fatal("a key was created beside existing seals")
	}
}

func sshValidationSave(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	bad := newSSH("db.internal")
	bad.SSH.Host = ""
	var se *SSHSettingsError
	if _, err := cfg.AddSSH(bad, nil, nil); !errors.As(err, &se) {
		t.Fatalf("AddSSH of an invalid draft = %v", err)
	}
	agent := newSSH("db.internal")
	agent.SSH.Auth = SSHAuthAgent
	if _, err := cfg.AddSSH(agent, nil, remembered(SecretSSHPassword, "x")); err == nil {
		t.Fatal("an agent profile took an SSH secret")
	}
	if len(cfg.sshOps) != 0 || len(cfg.Connections) != 0 {
		t.Fatal("a refused draft was recorded")
	}
	mustSave(t, cfg)
	if exists(filepath.Join(dir, sshFileName)) {
		t.Fatal("a refused draft was saved")
	}
}

func sshValidationLoad(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	good := mustAddSSH(t, cfg, newSSH("good.internal"), nil, nil)
	mustSave(t, cfg)
	var sf map[string]any
	json.Unmarshal([]byte(fileText(filepath.Join(dir, sshFileName))), &sf)
	recs := sf["connections"].([]any)
	rec := func(edit func(m map[string]any)) map[string]any {
		var m map[string]any
		b, _ := json.Marshal(recs[0])
		json.Unmarshal(b, &m)
		edit(m)
		return m
	}
	recs = append(recs,
		rec(func(m map[string]any) { m["id"] = "no-ssh-host"; m["ssh"].(map[string]any)["host"] = "" }),
		rec(func(m map[string]any) { m["id"] = "typed"; m["port"] = "x" }),
		rec(func(m map[string]any) {
			m["id"] = "agent-secret"
			m["ssh"].(map[string]any)["auth"] = "agent"
			m["ssh_secret"] = "v2:x"
		}),
	)
	sf["connections"] = recs
	b, _ := json.Marshal(sf)
	publishSSH(t, dir, string(b))

	again := Load()
	for _, e := range sshEntries(again) {
		want := SSHStateInvalid
		if e.RecordID == good.RecordID {
			want = ""
		}
		if e.SSHState != want {
			t.Errorf("%s: state %q, want %q", e.RecordID, e.SSHState, want)
		}
	}
	again.TouchSSH(good.RecordID)
	mustSave(t, again)
	if raw := fileText(filepath.Join(dir, sshFileName)); !strings.Contains(raw, `"port":"x"`) && !strings.Contains(raw, `"port": "x"`) {
		t.Fatal("a wrongly typed record was not written back as it was")
	}
}

func sshIPv6Save(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	c := newSSH("2001:DB8::0:1")
	c.SSH.Host = "FE80::0:1"
	conn := mustAddSSH(t, cfg, c, remembered(SecretDBPassword, "pw"), nil)
	mustSave(t, cfg)
	r := recordOf(t, dir, conn.RecordID)
	if r.Host != "2001:db8::1" || r.SSH.Host != "fe80::1" {
		t.Fatalf("stored %q, %q", r.Host, r.SSH.Host)
	}
	if db, _ := opened(t, dir, conn.RecordID); db != "pw" {
		t.Fatalf("opened %q", db)
	}
}

func sshCanaryDisk(t *testing.T) {
	const canary = "CANARY-d15c0e"
	dir := scratchConfigDir(t)
	cfg := Load()
	d := directConn("direct.example")
	cfg.AddOrUpdate(d)
	conn := mustAddSSH(t, cfg, newSSH("db.internal"), remembered(SecretDBPassword, canary), remembered(SecretSSHPassword, canary+"-ssh"))
	mustSave(t, cfg)
	cfg.SetSSHSecret(conn.RecordID, remembered(SecretDBPassword, canary+"-2"))
	mustSave(t, cfg)
	entries, _ := os.ReadDir(dir)
	if len(entries) < 3 {
		t.Fatalf("directory %v", dirNames(dir))
	}
	for _, e := range entries {
		if b, err := os.ReadFile(filepath.Join(dir, e.Name())); err == nil && leaks(string(b), canary) {
			t.Errorf("%s holds the secret", e.Name())
		}
	}
	if db, s := opened(t, dir, conn.RecordID); db != canary+"-2" || s != canary+"-ssh" {
		t.Fatal("the sealed secrets do not open")
	}
}

// The SSH file vanishing between its Lstat and its read fails closed.
func TestSSHFileVanishedDuringLoad(t *testing.T) {
	for name, load := range map[string]func() *Config{
		"load":     Load,
		"metadata": func() *Config { c, _ := LoadMetadata(); return c },
	} {
		t.Run(name, func(t *testing.T) {
			dir := scratchConfigDir(t)
			cfg := Load()
			mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
			mustSave(t, cfg)
			setFSStep(t, func(step, name string) error {
				if step == "open" && name == sshFileName {
					os.Remove(filepath.Join(dir, sshFileName))
				}
				return nil
			})
			again := load()
			if again.SSHError() == nil || len(sshEntries(again)) != 0 {
				t.Fatalf("SSHError %v; entries %+v", again.SSHError(), sshEntries(again))
			}
		})
	}
}

func TestSSHLoadRetriesFileReplacedDuringOpen(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
	mustSave(t, cfg)
	data := fileText(filepath.Join(dir, sshFileName))
	swaps := 0
	setFSStep(t, func(step, name string) error {
		if step == "open" && name == sshFileName && swaps < 2 {
			swaps++
			publishSSH(t, dir, data)
		}
		return nil
	})
	metadata := func() *Config {
		c, err := LoadMetadata()
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	for _, load := range []func() *Config{Load, metadata} {
		swaps = 0
		c := load()
		if swaps != 2 || c.SSHError() != nil || len(sshEntries(c)) != 1 {
			t.Fatalf("%d swaps; SSHError %v; %d entries", swaps, c.SSHError(), len(sshEntries(c)))
		}
	}
}

func TestDirectAliasSaveBesideUnreadableSSHFile(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		refused    bool
	}{
		{"unparsable", "{not json", true},
		{"future", `{"version":2,"connections":{}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := scratchConfigDir(t)
			cfg := Load()
			d := directConn("direct.example")
			cfg.AddOrUpdate(d)
			mustSave(t, cfg)
			publishSSH(t, dir, tc.data)
			cfg = Load()
			if err := cfg.SetProfile(d.GeneratedName(), "prod", AllowRead); err != nil {
				t.Fatal(err)
			}
			cfg.AddOrUpdate(directConn("other.example"))
			if err := cfg.Save(); (err != nil) != tc.refused {
				t.Fatalf("Save = %v; want refused %v", err, tc.refused)
			}
			again := Load()
			if n := len(again.direct()); n != 2 {
				t.Fatalf("%d direct entries saved, want 2", n)
			}
			if _, err := again.ProfileByName("prod"); (err != nil) != tc.refused {
				t.Fatalf("lookup = %v; want refused %v", err, tc.refused)
			}
		})
	}
}

func TestAliasMovesFromDirectToSSHInOneSave(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	d := directConn("direct.example")
	cfg.AddOrUpdate(d)
	cfg.SetProfile(d.GeneratedName(), "prod", AllowRead)
	s := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
	mustSave(t, cfg)
	cfg = Load()
	if err := cfg.SetProfile(d.GeneratedName(), "", ""); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetProfile(s.Name, "prod", AllowRead); err != nil {
		t.Fatal(err)
	}
	mustSave(t, cfg)
	if recordOf(t, dir, s.RecordID).Profile != "prod" {
		t.Fatal("the alias moved off the direct profile was lost")
	}
	if got, err := Load().ProfileByName("prod"); err != nil || got.RecordID != s.RecordID {
		t.Fatalf("lookup %s, %v", got.RecordID, err)
	}
}

func TestSSHInvalidRowsDeletable(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	keep := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
	mustSave(t, cfg)
	data := fileText(filepath.Join(dir, sshFileName))
	publishSSH(t, dir, strings.Replace(data, `"connections": [`,
		`"connections": [{"id":"x","port":"bad"},{"host":"h","port":5432},{"id":"x","host":"dup"},{"id":"x","host":"dup2"},`, 1))
	cfg = Load()
	n := 0
	for _, e := range sshEntries(cfg) {
		if e.SSHState == SSHStateInvalid {
			if !cfg.DeleteSSHEntry(e) {
				t.Fatalf("no delete for %+v", e)
			}
			n++
		}
	}
	if n != 4 || len(sshEntries(cfg)) != 1 {
		t.Fatalf("%d invalid rows deleted; %d left", n, len(sshEntries(cfg)))
	}
	mustSave(t, cfg)
	if recs := sshFileOf(t, dir).Connections; len(recs) != 1 || recs[0].ID != keep.RecordID {
		t.Fatalf("file %+v", recs)
	}
}

func TestReauthorizeDuringSaveKeepsNewRecord(t *testing.T) {
	scratchConfigDir(t)
	cfg := Load()
	conn := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
	mustSave(t, cfg)
	cfg = Load()
	cfg.TouchSSH(conn.RecordID)
	j := cfg.BeginSave()
	if err := j.Run(); err != nil {
		t.Fatal(err)
	}
	snap, _ := cfg.SSHSnapshot(conn.RecordID)
	intent := newSSH("db.internal")
	intent.SSH.Port = 2222
	nc, err := reauthorize(cfg, snap, intent, nil, nil, nil)
	cfg.EndSave(j)
	if errors.Is(err, ErrSettingsBusy) {
		nc, err = reauthorize(cfg, snap, intent, nil, nil, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	if e := sshEntries(cfg); len(e) != 1 || e[0].RecordID != nc.RecordID {
		t.Fatalf("entries %+v; want only %s", e, nc.RecordID)
	}
}

func TestReauthorizeRefusals(t *testing.T) {
	t.Run("secret_kind", func(t *testing.T) {
		dir := scratchConfigDir(t)
		cfg := Load()
		conn := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
		mustSave(t, cfg)
		before := fileText(filepath.Join(dir, sshFileName))
		for _, h := range [][2]*SecretHolder{
			{nil, remembered(SecretSSHPassphrase, "x")},
			{remembered(SecretSSHPassword, "x"), nil},
		} {
			snap, _ := cfg.SSHSnapshot(conn.RecordID)
			if _, err := reauthorize(cfg, snap, newSSH("db.internal"), h[0], h[1], nil); err == nil {
				t.Fatal("a secret of the wrong kind was accepted")
			}
		}
		if fileText(filepath.Join(dir, sshFileName)) != before {
			t.Fatal("a refused reauthorization wrote")
		}
	})
	t.Run("changed", func(t *testing.T) {
		scratchConfigDir(t)
		cfg := Load()
		conn := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
		mustSave(t, cfg)
		cfg = Load()
		snap, _ := cfg.SSHSnapshot(conn.RecordID)
		other := Load()
		if err := other.SetSSHFields(conn.RecordID, "renamed", "otherdb"); err != nil {
			t.Fatal(err)
		}
		mustSave(t, other)
		if _, err := reauthorize(cfg, snap, newSSH("db.internal"), nil, nil, nil); err == nil {
			t.Fatal("a changed record reauthorized")
		}
		if e := sshEntries(cfg); len(e) != 1 || e[0].Name != "renamed" || e[0].Database != "otherdb" {
			t.Fatalf("entries %+v; want the file's record", e)
		}
		if _, ok := cfg.SSHSnapshot(conn.RecordID); !ok {
			t.Fatal("the refreshed record has no snapshot")
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		dir := scratchConfigDir(t)
		cfg := Load()
		conn := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
		mustSave(t, cfg)
		before := fileText(filepath.Join(dir, sshFileName))
		cfg.unreadable = errors.New("unreadable")
		snap, _ := cfg.SSHSnapshot(conn.RecordID)
		if _, err := reauthorize(cfg, snap, newSSH("db.internal"), nil, nil, nil); err == nil {
			t.Fatal("reauthorized beside an unreadable config.json")
		}
		if fileText(filepath.Join(dir, sshFileName)) != before {
			t.Fatal("a refused reauthorization wrote")
		}
	})
}

func TestSSHTouchKeepsLaterLastUsed(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	conn := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
	mustSave(t, cfg)
	a, b := Load(), Load()
	t0 := time.Now().Add(time.Hour).Truncate(time.Second).UTC() // after the insert
	setSSHNow(t, t0)
	a.TouchSSH(conn.RecordID)
	setSSHNow(t, t0.Add(time.Hour))
	b.TouchSSH(conn.RecordID)
	mustSave(t, b)
	mustSave(t, a)
	if got := recordOf(t, dir, conn.RecordID).LastUsed; got != t0.Add(time.Hour).Format(time.RFC3339) {
		t.Fatalf("last_used %s went back", got)
	}
}

func TestSSHStateWithoutKeyAfterSave(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	conn := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
	mustSave(t, cfg)
	os.Remove(filepath.Join(dir, keyFileName))
	cfg = Load()
	cfg.TouchSSH(conn.RecordID)
	mustSave(t, cfg)
	if st := sshEntries(cfg)[0].SSHState; st != SSHStateNotAuthorized {
		t.Fatalf("state %q after a save with no key", st)
	}
}

func TestSSHSaveDropsQueuedSecrets(t *testing.T) {
	scratchConfigDir(t)
	cfg := Load()
	conn := mustAddSSH(t, cfg, newSSH("db.internal"), remembered(SecretDBPassword, "a"), nil)
	if err := cfg.SetSSHSecret(conn.RecordID, remembered(SecretDBPassword, "b")); err != nil {
		t.Fatal(err)
	}
	var held []*SecretHolder
	for _, op := range cfg.sshOps {
		for _, h := range []*SecretHolder{op.db, op.ssh} {
			if h != nil {
				held = append(held, h)
			}
		}
	}
	mustSave(t, cfg)
	if len(held) != 2 {
		t.Fatalf("%d holders queued", len(held))
	}
	for _, h := range held {
		if h.Value() != nil {
			t.Fatal("a queued secret outlived its save")
		}
	}
}

func TestSSHUnavailableWithoutUserConfigDir(t *testing.T) {
	scratchConfigDir(t)
	cfg := Load()
	mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
	mustSave(t, cfg)
	home := os.Getenv(configHomeEnv[len(configHomeEnv)-1])
	data := fileText(filepath.Join(home, "pgms", sshFileName))
	cwd := t.TempDir()
	t.Chdir(cwd)
	for _, env := range configHomeEnv {
		t.Setenv(env, "")
	}
	if _, err := os.UserConfigDir(); err == nil {
		t.Skip("os.UserConfigDir needs no environment here")
	}
	os.MkdirAll(filepath.Join(cwd, "pgms"), 0o700)
	publishSSH(t, filepath.Join(cwd, "pgms"), data)
	cfg = Load()
	if cfg.SSHError() == nil || len(sshEntries(cfg)) != 0 {
		t.Fatalf("SSH profiles loaded from %q: %v", cwd, cfg.SSHError())
	}
	if _, err := cfg.AddSSH(newSSH("other"), nil, nil); err == nil {
		t.Fatal("AddSSH beside no per-user config directory")
	}
	// A direct alias save takes no lock on that SSH file.
	d := directConn("direct.example")
	cfg.AddOrUpdate(d)
	if err := cfg.SetProfile(d.GeneratedName(), "x", AllowRead); err != nil {
		t.Fatal(err)
	}
	mustSave(t, cfg)
	if lock := filepath.Join(cwd, "pgms", sshLockName); exists(lock) {
		t.Fatalf("%s created", lock)
	}
}

func TestSSHTempsSweptAtLoad(t *testing.T) {
	dir := scratchConfigDir(t)
	os.MkdirAll(dir, 0o700)
	tmp := filepath.Join(dir, sshFileName+".tmp123")
	os.WriteFile(tmp, []byte("x"), 0o600)
	old := time.Now().Add(-time.Hour)
	os.Chtimes(tmp, old, old)
	Load()
	if exists(tmp) {
		t.Fatal("a stale SSH temp survived Load")
	}
}

func TestSSHReplayRefusesAliasTakenInFile(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	s1 := mustAddSSH(t, cfg, newSSH("one.internal"), nil, nil)
	s2 := mustAddSSH(t, cfg, newSSH("two.internal"), nil, nil)
	mustSave(t, cfg)
	a, b := Load(), Load()
	if err := a.SetSSHProfile(s1.RecordID, "orders", AllowRead); err != nil {
		t.Fatal(err)
	}
	if err := b.SetSSHProfile(s2.RecordID, "Orders", AllowRead); err != nil {
		t.Fatal(err)
	}
	mustSave(t, a)
	if err := b.Save(); !errors.As(err, new(*AliasTakenError)) {
		t.Fatalf("second save = %v, want *AliasTakenError", err)
	}
	if recordOf(t, dir, s2.RecordID).Profile != "" {
		t.Fatal("two records hold one alias")
	}
}

func TestAddSSHRefusesTakenAlias(t *testing.T) {
	scratchConfigDir(t)
	cfg := Load()
	d := directConn("direct.example")
	cfg.AddOrUpdate(d)
	cfg.SetProfile(d.GeneratedName(), "prod", AllowRead)
	c := newSSH("db.internal")
	c.Profile, c.MaxAllow = "PROD", AllowRead
	if _, err := cfg.AddSSH(c, nil, nil); !errors.As(err, new(*AliasTakenError)) {
		t.Fatalf("AddSSH = %v, want *AliasTakenError", err)
	}
}

func TestSSHInsertBesideUnreadableConfigCreatesNoKey(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	keyFile := filepath.Join(dir, keyFileName)
	os.Remove(keyFile)
	mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
	os.MkdirAll(filepath.Join(dir, "config.json"), 0o700) // read fails
	cfg.Save()
	if exists(keyFile) {
		t.Fatal("a key was created though config.json could hold seals")
	}
}

func TestSSHReplaySkipsDuplicateInsert(t *testing.T) {
	dir := scratchConfigDir(t)
	a, b := Load(), Load()
	c := newSSH("one.internal")
	c.RecordID = newRecordID()
	mustAddSSH(t, a, c, nil, nil)
	c.Host = "two.internal"
	mustAddSSH(t, b, c, nil, nil)
	mustSave(t, a)
	mustSave(t, b)
	if recs := sshFileOf(t, dir).Connections; len(recs) != 1 || recs[0].Host != "one.internal" {
		t.Fatalf("file %+v", recs)
	}
}

func TestSSHNameAliasSpoofingAcrossFiles(t *testing.T) {
	t.Run("lookup_direct_alias", func(t *testing.T) {
		dir := scratchConfigDir(t)
		cfg := Load()
		d := directConn("direct.example")
		cfg.AddOrUpdate(d)
		cfg.SetProfile(d.GeneratedName(), "prod", AllowRead)
		mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
		mustSave(t, cfg)
		publishSSH(t, dir, strings.Replace(fileText(filepath.Join(dir, sshFileName)), `"name": ""`, `"name": "prod"`, 1))
		if _, err := Load().ProfileByName("prod"); !errors.Is(err, ErrProfileAmbiguous) {
			t.Fatalf("lookup = %v, want ErrProfileAmbiguous", err)
		}
	})
	t.Run("lookup_ssh_alias", func(t *testing.T) {
		dir := scratchConfigDir(t)
		cfg := Load()
		c := newSSH("db.internal")
		c.Profile, c.MaxAllow = "tunnel", AllowRead
		mustAddSSH(t, cfg, c, nil, nil)
		mustSave(t, cfg)
		os.WriteFile(filepath.Join(dir, "config.json"),
			[]byte(`{"connections":[{"name":"tunnel","host":"h","port":5432,"database":"d","user":"u"}]}`), 0o600)
		if _, err := Load().ProfileByName("tunnel"); !errors.Is(err, ErrProfileAmbiguous) {
			t.Fatalf("lookup = %v, want ErrProfileAmbiguous", err)
		}
	})
	// Aliases hold no comma, so only an explicit name can collide with one.
	t.Run("memory", func(t *testing.T) {
		dir := scratchConfigDir(t)
		os.MkdirAll(dir, 0o700)
		os.WriteFile(filepath.Join(dir, "config.json"),
			[]byte(`{"connections":[{"name":"plain","host":"h","port":5432,"database":"d","user":"u"}]}`), 0o600)
		cfg := Load()
		d := directConn("direct.example")
		cfg.AddOrUpdate(d)
		s := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
		if err := cfg.SetProfile(s.Name, "PLAIN", AllowRead); !errors.As(err, new(*AliasTakenError)) {
			t.Fatalf("SSH alias = a direct name: %v", err)
		}
		if err := cfg.SetSSHFields(s.RecordID, "tun", s.Database); err != nil {
			t.Fatal(err)
		}
		if err := cfg.SetProfile(d.GeneratedName(), "TUN", AllowRead); !errors.As(err, new(*AliasTakenError)) {
			t.Fatalf("direct alias = an SSH name: %v", err)
		}
		cfg.SetProfile(d.GeneratedName(), "prod", AllowRead)
		if err := cfg.SetSSHFields(s.RecordID, "PROD", s.Database); err == nil {
			t.Fatal("an SSH name took a direct alias")
		}
	})
	t.Run("locked_direct", func(t *testing.T) {
		scratchConfigDir(t)
		cfg := Load()
		d := directConn("direct.example")
		cfg.AddOrUpdate(d)
		s := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
		mustSave(t, cfg)
		a, b := Load(), Load()
		if err := a.SetSSHFields(s.RecordID, "foo", s.Database); err != nil {
			t.Fatal(err)
		}
		mustSave(t, a)
		if err := b.SetProfile(d.GeneratedName(), "FOO", AllowRead); err != nil {
			t.Fatal(err)
		}
		if err := b.Save(); !errors.As(err, new(*AliasTakenError)) {
			t.Fatalf("Save = %v, want *AliasTakenError", err)
		}
		if _, err := Load().ProfileByName("foo"); err != nil {
			t.Fatalf("lookup = %v", err)
		}
	})
	t.Run("locked_ssh", func(t *testing.T) {
		dir := scratchConfigDir(t)
		cfg := Load()
		s := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
		mustSave(t, cfg)
		b := Load()
		os.WriteFile(filepath.Join(dir, "config.json"),
			[]byte(`{"connections":[{"name":"plain","host":"h","port":5432,"database":"d","user":"u"}]}`), 0o600)
		if err := b.SetSSHProfile(s.RecordID, "Plain", AllowRead); err != nil {
			t.Fatal(err)
		}
		if err := b.Save(); !errors.As(err, new(*AliasTakenError)) {
			t.Fatalf("Save = %v, want *AliasTakenError", err)
		}
		if recordOf(t, dir, s.RecordID).Profile != "" {
			t.Fatal("the SSH file took a direct name as an alias")
		}
	})
}

// A pgms.key the SSH policy refuses (an extra hard link) leaves the SSH
// profiles unauthorized and the direct passwords open, as before SSH.
func TestSSHKeyPolicyFailureKeepsDirectPasswords(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	d := directConn("direct.example")
	d.Password, d.RememberPassword = "pw", true
	cfg.AddOrUpdate(d)
	mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
	mustSave(t, cfg)
	if err := os.Link(filepath.Join(dir, keyFileName), filepath.Join(dir, "backup")); err != nil {
		t.Skip(err)
	}
	cfg = Load()
	if got := cfg.direct()[0].Password; got != "pw" {
		t.Fatalf("direct password %q", got)
	}
	if st := sshEntries(cfg)[0].SSHState; st != SSHStateNotAuthorized {
		t.Fatalf("SSH state %q", st)
	}
}

// An SSH lock the policy refuses refuses only a direct alias: the rest of
// the save is written, and the alias does not block later saves.
func TestDirectAliasSaveBesideRefusedSSHLock(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	d := directConn("direct.example")
	cfg.AddOrUpdate(d)
	mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
	mustSave(t, cfg)
	if err := os.Link(filepath.Join(dir, sshLockName), filepath.Join(dir, "lock.bak")); err != nil {
		t.Skip(err)
	}
	cfg = Load()
	cfg.SetProfile(d.GeneratedName(), "prod", AllowRead)
	cfg.AddOrUpdate(directConn("other.example"))
	if err := cfg.Save(); err == nil {
		t.Fatal("the alias was saved unchecked")
	}
	if n := len(Load().direct()); n != 2 {
		t.Fatalf("%d direct entries saved, want 2", n)
	}
	cfg.AddOrUpdate(directConn("third.example"))
	mustSave(t, cfg)
}

// Id-based mutators refuse an invalid record: one with no ssh object, or
// one of two records sharing an id, both invalid; a queued op on an id the
// file now holds twice is dropped.
func TestSSHInvalidRecordRefusesIDMutators(t *testing.T) {
	t.Run("null_ssh", func(t *testing.T) {
		dir := scratchConfigDir(t)
		cfg := Load()
		mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
		mustSave(t, cfg)
		publishSSH(t, dir, strings.Replace(fileText(filepath.Join(dir, sshFileName)), `"connections": [`,
			`"connections": [{"id":"nul","host":"h","port":5432,"ssh":null},`, 1))
		cfg = Load()
		for name, err := range map[string]error{
			"SetSSHSecret":  cfg.SetSSHSecret("nul", remembered(SecretSSHPassword, "x")),
			"SetSSHFields":  cfg.SetSSHFields("nul", "n", "d"),
			"SetSSHProfile": cfg.SetSSHProfile("nul", "nul", AllowRead),
		} {
			if err == nil {
				t.Errorf("%s accepted an invalid record", name)
			}
		}
		if cfg.TouchSSH("nul") || cfg.DeleteSSH("nul") {
			t.Error("touch or delete by id accepted an invalid record")
		}
		if _, ok := cfg.SSHSnapshot("nul"); ok {
			t.Error("snapshot of an invalid record")
		}
	})
	t.Run("duplicate_id", func(t *testing.T) {
		dir := scratchConfigDir(t)
		cfg := Load()
		s := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
		mustSave(t, cfg)
		a := Load()
		if err := a.SetSSHFields(s.RecordID, "renamed", s.Database); err != nil {
			t.Fatal(err)
		}
		sf := sshFileOf(t, dir)
		dup := sf.Connections[0]
		dup.Host = "other.internal"
		sf.Connections = append(sf.Connections, dup)
		data, _ := json.MarshalIndent(&sf, "", "  ")
		publishSSH(t, dir, string(data))
		cfg = Load()
		for _, e := range sshEntries(cfg) {
			if e.SSHState != SSHStateInvalid {
				t.Fatalf("%s: state %q with a shared id", e.Host, e.SSHState)
			}
		}
		if err := cfg.SetSSHSecret(s.RecordID, remembered(SecretSSHPassword, "x")); err == nil {
			t.Fatal("set secret on a shared id")
		}
		mustSave(t, a)
		for _, r := range sshFileOf(t, dir).Connections {
			if r.Name == "renamed" {
				t.Fatalf("an op replayed onto %s, one of two records sharing its id", r.Host)
			}
		}
	})
}

// The sweep of SSH temps never follows a link: an SSH file that is a link
// leaves the temps beside its target alone.
func TestSSHTempSweepFollowsNoLink(t *testing.T) {
	dir := scratchConfigDir(t)
	os.MkdirAll(dir, 0o700)
	other := t.TempDir()
	target := filepath.Join(other, sshFileName)
	os.WriteFile(target, []byte(`{"version":1,"connections":[]}`), 0o600)
	if err := os.Symlink(target, filepath.Join(dir, sshFileName)); err != nil {
		t.Skip(err)
	}
	foreign := filepath.Join(other, sshFileName+".tmp1")
	os.WriteFile(foreign, []byte("x"), 0o600)
	old := time.Now().Add(-time.Hour)
	os.Chtimes(foreign, old, old)
	Load()
	if !exists(foreign) {
		t.Fatal("the sweep followed the link")
	}
}

// deleteInvalid deletes c's first invalid SSH row whose host is host ("":
// any).
func deleteInvalid(t *testing.T, c *Config, host string) {
	t.Helper()
	for _, e := range sshEntries(c) {
		if e.SSHState == SSHStateInvalid && (host == "" || e.Host == host) {
			if !c.DeleteSSHEntry(e) {
				t.Fatalf("no delete for %+v", e)
			}
			return
		}
	}
	t.Fatalf("no invalid row %q", host)
}

// An invalid row is deleted by its position among the rows sharing its id
// and bytes, never another's; a delete whose identical rows changed in
// count since the load is refused; a row with HTML characters, rewritten
// escaped by another save, still matches.
func TestSSHInvalidRowHandle(t *testing.T) {
	t.Run("exact_row", func(t *testing.T) {
		dir := scratchConfigDir(t)
		cfg := Load()
		s := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
		mustSave(t, cfg)
		sf := sshFileOf(t, dir)
		sf.Connections = append(sf.Connections, sshRecord{ID: "x", Host: "a"}, sshRecord{ID: "x", Host: "b"}, sshRecord{ID: "x", Host: "c"})
		data, _ := json.MarshalIndent(&sf, "", "  ")
		publishSSH(t, dir, string(data))
		cfg = Load()
		deleteInvalid(t, cfg, "b")
		mustSave(t, cfg)
		var hosts []string
		for _, r := range sshFileOf(t, dir).Connections {
			hosts = append(hosts, r.Host)
		}
		if !slices.Equal(hosts, []string{s.Host, "a", "c"}) {
			t.Fatalf("rows left %q", hosts)
		}
	})
	t.Run("identical_rows_changed", func(t *testing.T) {
		dir := scratchConfigDir(t)
		cfg := Load()
		mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
		mustSave(t, cfg)
		row := `{"id":"x","port":"bad"},`
		publishSSH(t, dir, strings.Replace(fileText(filepath.Join(dir, sshFileName)), `"connections": [`, `"connections": [`+row+row, 1))
		a, b := Load(), Load()
		deleteInvalid(t, b, "")
		mustSave(t, b)
		deleteInvalid(t, a, "")
		if err := a.Save(); !errors.Is(err, ErrSSHRowChanged) {
			t.Fatalf("Save = %v, want ErrSSHRowChanged", err)
		}
		if n := strings.Count(fileText(filepath.Join(dir, sshFileName)), `"bad"`); n != 1 {
			t.Fatalf("%d identical rows left, want 1", n)
		}
	})
	t.Run("html_escaped", func(t *testing.T) {
		dir := scratchConfigDir(t)
		cfg := Load()
		s := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
		mustSave(t, cfg)
		publishSSH(t, dir, strings.Replace(fileText(filepath.Join(dir, sshFileName)), `"connections": [`,
			`"connections": [{"id":"x","host":"<&>","port":"bad"},`, 1))
		a, b := Load(), Load()
		b.TouchSSH(s.RecordID)
		mustSave(t, b)
		deleteInvalid(t, a, "")
		mustSave(t, a)
		if recs := sshFileOf(t, dir).Connections; len(recs) != 1 {
			t.Fatalf("%d rows left, want 1", len(recs))
		}
	})
}

// A custom SSH name may not be a direct alias or name, nor another SSH
// record's alias, at insert or rename.
func TestSSHNameRefusesTakenNames(t *testing.T) {
	scratchConfigDir(t)
	cfg := Load()
	d := directConn("direct.example")
	cfg.AddOrUpdate(d)
	cfg.SetProfile(d.GeneratedName(), "prod", AllowRead)
	a := newSSH("a.internal")
	a.Profile, a.MaxAllow = "tun", AllowRead
	sa := mustAddSSH(t, cfg, a, nil, nil)
	for _, name := range []string{"PROD", d.GeneratedName(), "TUN"} {
		c := newSSH("b.internal")
		c.Name = name
		if _, err := cfg.AddSSH(c, nil, nil); err == nil {
			t.Errorf("AddSSH took the name %q", name)
		}
	}
	sb := mustAddSSH(t, cfg, newSSH("b.internal"), nil, nil)
	if err := cfg.SetSSHFields(sb.RecordID, "Tun", sb.Database); err == nil {
		t.Fatal("SetSSHFields took another SSH record's alias")
	}
	if err := cfg.SetSSHFields(sa.RecordID, "tun", sa.Database); err != nil {
		t.Fatalf("a record's own alias as its name: %v", err)
	}
}

// pick, as SetProfile and RemoveConnection address an entry, is
// ProfileByName's choice: an SSH alias over another SSH record's name.
func TestSSHPickPrefersAlias(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	a := newSSH("a.internal")
	a.Profile, a.MaxAllow = "foo", AllowRead
	sa := mustAddSSH(t, cfg, a, nil, nil)
	sb := mustAddSSH(t, cfg, newSSH("b.internal"), nil, nil)
	mustSave(t, cfg)
	sf := sshFileOf(t, dir)
	for i := range sf.Connections {
		if sf.Connections[i].ID == sb.RecordID {
			sf.Connections[i].Name = "foo" // hand edit
		}
	}
	data, _ := json.MarshalIndent(&sf, "", "  ")
	publishSSH(t, dir, string(data))
	cfg = Load()
	if err := cfg.SetProfile("foo", "bar", AllowRead); err != nil {
		t.Fatal(err)
	}
	for _, e := range sshEntries(cfg) {
		if want := map[string]string{sa.RecordID: "bar", sb.RecordID: ""}[e.RecordID]; e.Profile != want {
			t.Fatalf("%s: alias %q, want %q", e.Host, e.Profile, want)
		}
	}
}

// A secret the Remember box does not keep, or an empty one, is never
// queued.
func TestSSHUnrememberedSecretNotQueued(t *testing.T) {
	scratchConfigDir(t)
	cfg := Load()
	mustAddSSH(t, cfg, newSSH("db.internal"), NewSecret(SecretDBPassword, []byte("pw"), false),
		NewSecret(SecretSSHPassword, nil, true))
	if op := cfg.sshOps[0]; op.db != nil || op.ssh != nil {
		t.Fatal("a secret not to be remembered was queued")
	}
}

// An alias move off a direct entry whose SSH half another process took
// first is refused in both files: the direct entry keeps it.
func TestAliasMoveRefusedWhenSSHHalfTaken(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	d := directConn("direct.example")
	cfg.AddOrUpdate(d)
	cfg.SetProfile(d.GeneratedName(), "bar", AllowRead)
	s := mustAddSSH(t, cfg, newSSH("s.internal"), nil, nil)
	tt := mustAddSSH(t, cfg, newSSH("t.internal"), nil, nil)
	mustSave(t, cfg)
	a, b := Load(), Load()
	if err := b.SetSSHProfile(tt.RecordID, "foo", AllowRead); err != nil {
		t.Fatal(err)
	}
	mustSave(t, b)
	if err := a.SetProfile(d.GeneratedName(), "foo", AllowRead); err != nil {
		t.Fatal(err)
	}
	if err := a.SetSSHProfile(s.RecordID, "bar", AllowRead); err != nil {
		t.Fatal(err)
	}
	a.Save()
	got := Load()
	if e, err := got.ProfileByName("bar"); err != nil || e.SSH != nil {
		t.Fatalf("bar: %+v, %v; want the direct entry", e, err)
	}
	if recordOf(t, dir, s.RecordID).Profile != "" || recordOf(t, dir, tt.RecordID).Profile != "foo" {
		t.Fatal("the SSH half of a refused move was committed")
	}
}

func TestSSHStateMutantGaps(t *testing.T) {
	t.Run("v1_value", func(t *testing.T) {
		dir := scratchConfigDir(t)
		cfg := Load()
		s := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
		mustSave(t, cfg)
		publishSSH(t, dir, strings.Replace(fileText(filepath.Join(dir, sshFileName)), `"password": ""`, `"password": "v1:abc"`, 1))
		if st := sshEntries(Load())[0].SSHState; st != SSHStateNotAuthorized {
			t.Fatalf("%s: state %q", s.RecordID, st)
		}
	})
	t.Run("alias_twice", func(t *testing.T) {
		dir := scratchConfigDir(t)
		cfg := Load()
		a := newSSH("a.internal")
		a.Profile, a.MaxAllow = "foo", AllowRead
		mustAddSSH(t, cfg, a, nil, nil)
		b := mustAddSSH(t, cfg, newSSH("b.internal"), nil, nil)
		mustSave(t, cfg)
		sf := sshFileOf(t, dir)
		for i := range sf.Connections {
			if sf.Connections[i].ID == b.RecordID {
				sf.Connections[i].Profile, sf.Connections[i].MaxAllow = "FOO", AllowRead
			}
		}
		data, _ := json.MarshalIndent(&sf, "", "  ")
		publishSSH(t, dir, string(data))
		if _, err := Load().ProfileByName("foo"); !errors.Is(err, ErrProfileAmbiguous) {
			t.Fatalf("Load lookup = %v", err)
		}
		m, _ := LoadMetadata()
		if _, err := m.ProfileByName("foo"); !errors.Is(err, ErrProfileAmbiguous) {
			t.Fatalf("LoadMetadata lookup = %v", err)
		}
	})
	t.Run("key_in_both_files", func(t *testing.T) {
		dir := scratchConfigDir(t)
		cfg := Load()
		s := newSSH("db.internal")
		key := s.GeneratedName()
		d := directConn("db.internal")
		cfg.AddOrUpdate(d)
		mustAddSSH(t, cfg, s, nil, nil)
		mustSave(t, cfg)
		// Hand-edited: the direct entry named as the SSH profile's generated
		// name, so the key matches one record in each file.
		path := filepath.Join(dir, "config.json")
		os.WriteFile(path, []byte(strings.Replace(fileText(path), d.GeneratedName(), key, 1)), 0o600)
		cfg = Load()
		before := slices.Clone(cfg.Connections)
		if err := cfg.SetProfile(key, "x", AllowRead); !errors.Is(err, ErrProfileAmbiguous) {
			t.Fatalf("SetProfile = %v", err)
		}
		if cfg.RemoveConnection(key) {
			t.Fatal("RemoveConnection removed by an ambiguous key")
		}
		if !reflect.DeepEqual(cfg.Connections, before) || len(cfg.ops)+len(cfg.sshOps) != 0 {
			t.Fatal("an ambiguous key changed something")
		}
	})
	t.Run("own_alias", func(t *testing.T) {
		scratchConfigDir(t)
		cfg := Load()
		a := newSSH("a.internal")
		a.Profile, a.MaxAllow = "foo", AllowRead
		mustAddSSH(t, cfg, a, nil, nil)
		b := newSSH("b.internal")
		b.Profile, b.MaxAllow = "bee", AllowRead
		sb := mustAddSSH(t, cfg, b, nil, nil)
		if err := cfg.SetSSHProfile(sb.RecordID, "FOO", AllowRead); !errors.As(err, new(*AliasTakenError)) {
			t.Fatalf("SetSSHProfile(another's alias) = %v", err)
		}
		if err := cfg.SetSSHProfile(sb.RecordID, "BEE", AllowRead); err != nil {
			t.Fatalf("SetSSHProfile(own alias) = %v", err)
		}
	})
	t.Run("replay_alias_vs_published_name", func(t *testing.T) {
		dir := scratchConfigDir(t)
		cfg := Load()
		s1 := mustAddSSH(t, cfg, newSSH("one.internal"), nil, nil)
		s2 := mustAddSSH(t, cfg, newSSH("two.internal"), nil, nil)
		mustSave(t, cfg)
		a, b := Load(), Load()
		if err := a.SetSSHProfile(s1.RecordID, "foo", AllowRead); err != nil {
			t.Fatal(err)
		}
		if err := b.SetSSHFields(s2.RecordID, "FOO", s2.Database); err != nil {
			t.Fatal(err)
		}
		mustSave(t, b)
		if err := a.Save(); !errors.As(err, new(*AliasTakenError)) {
			t.Fatalf("Save = %v, want *AliasTakenError", err)
		}
		if recordOf(t, dir, s1.RecordID).Profile != "" {
			t.Fatal("an alias equal to another record's name was saved")
		}
	})
	t.Run("reauthorize_keeps_pending", func(t *testing.T) {
		scratchConfigDir(t)
		cfg := Load()
		sa := mustAddSSH(t, cfg, newSSH("a.internal"), nil, nil)
		sb := mustAddSSH(t, cfg, newSSH("b.internal"), nil, nil)
		mustSave(t, cfg)
		cfg = Load()
		if err := cfg.SetSSHFields(sb.RecordID, "bee", sb.Database); err != nil {
			t.Fatal(err)
		}
		snap, _ := cfg.SSHSnapshot(sa.RecordID)
		if _, err := reauthorize(cfg, snap, newSSH("a.internal"), nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(sshEntries(cfg), func(e Connection) bool { return e.RecordID == sb.RecordID && e.Name == "bee" }) {
			t.Fatal("a pending rename was lost by Reauthorize")
		}
	})
}

// SetSSHSecret follows the holder's Remember box: an unremembered or empty
// secret clears the seal and its flag, as a clear-seal; nil is refused.
func TestSSHSetSecretFollowsRemember(t *testing.T) {
	for _, leg := range []string{"unremembered", "empty"} {
		t.Run(leg, func(t *testing.T) {
			dir := scratchConfigDir(t)
			cfg := Load()
			conn := mustAddSSH(t, cfg, newSSH("db.internal"), remembered(SecretDBPassword, "good"), nil)
			mustSave(t, cfg)
			cfg = Load()
			h := NewSecret(SecretDBPassword, []byte("new"), false)
			if leg == "empty" {
				h = remembered(SecretDBPassword, "")
			}
			if err := cfg.SetSSHSecret(conn.RecordID, h); err != nil {
				t.Fatal(err)
			}
			mustSave(t, cfg)
			if r := recordOf(t, dir, conn.RecordID); r.RememberPassword || r.Password != "" {
				t.Fatalf("remember %v, seal %q", r.RememberPassword, r.Password)
			}
		})
	}
	t.Run("nil", func(t *testing.T) {
		scratchConfigDir(t)
		cfg := Load()
		conn := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
		if err := cfg.SetSSHSecret(conn.RecordID, nil); err == nil {
			t.Fatal("a nil secret accepted")
		}
	})
}

// AddSSH refuses an id a wrong-typed record of the file holds.
func TestAddSSHIDOfRawRecord(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	conn := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
	mustSave(t, cfg)
	path := filepath.Join(dir, sshFileName)
	publishSSH(t, dir, strings.Replace(fileText(path), `"port": 5432`, `"port": "x"`, 1))
	cfg = Load()
	c := newSSH("other.internal")
	c.RecordID = conn.RecordID
	if _, err := cfg.AddSSH(c, nil, nil); err == nil {
		t.Fatal("AddSSH reused a raw record's id")
	}
}

// A queued insert that cannot be sealed (no key beside seals) stops
// blocking SSH saves once its draft is deleted.
func TestSSHDeletedUnsealableDraftUnblocksSave(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	mustAddSSH(t, cfg, newSSH("a.internal"), remembered(SecretDBPassword, "pw"), nil)
	mustSave(t, cfg)
	key := filepath.Join(dir, keyFileName)
	os.Remove(key)
	cfg = Load()
	draft := mustAddSSH(t, cfg, newSSH("b.internal"), nil, nil)
	if err := cfg.Save(); err == nil {
		t.Fatal("an insert saved without the key")
	}
	if !cfg.DeleteSSH(draft.RecordID) {
		t.Fatal("DeleteSSH refused the draft")
	}
	mustSave(t, cfg)
	if n := len(sshFileOf(t, dir).Connections); n != 1 || exists(key) {
		t.Fatalf("%d records; key created %v", n, exists(key))
	}
}

// SetSSHFields given the generated name, the current one or the one for
// the new database, stores no explicit name.
func TestSSHFieldsGeneratedNameNotStored(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	conn := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
	next := conn
	next.Database = "other"
	for _, c := range []Connection{conn, next} {
		if err := cfg.SetSSHFields(conn.RecordID, c.GeneratedName(), c.Database); err != nil {
			t.Fatal(err)
		}
		mustSave(t, cfg)
		if r := recordOf(t, dir, conn.RecordID); r.Name != "" || r.Database != c.Database {
			t.Fatalf("name %q, database %q", r.Name, r.Database)
		}
	}
}

// One save that moves aliases both ways across the files: an SSH alias
// cleared, a direct entry taking it, another SSH record taking the direct
// entry's old alias.
func TestAliasSwapAcrossFilesInOneSave(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	d := directConn("direct.example")
	cfg.AddOrUpdate(d)
	if err := cfg.SetProfile(d.GeneratedName(), "y", AllowRead); err != nil {
		t.Fatal(err)
	}
	a := newSSH("a.internal")
	a.Profile, a.MaxAllow = "x", AllowRead
	sa := mustAddSSH(t, cfg, a, nil, nil)
	sb := mustAddSSH(t, cfg, newSSH("b.internal"), nil, nil)
	mustSave(t, cfg)
	cfg = Load()
	for _, err := range []error{
		cfg.SetSSHProfile(sa.RecordID, "", ""),
		cfg.SetProfile(d.GeneratedName(), "x", AllowRead),
		cfg.SetSSHProfile(sb.RecordID, "y", AllowRead),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	mustSave(t, cfg)
	if recordOf(t, dir, sa.RecordID).Profile != "" || recordOf(t, dir, sb.RecordID).Profile != "y" {
		t.Fatalf("SSH aliases: %q, %q", recordOf(t, dir, sa.RecordID).Profile, recordOf(t, dir, sb.RecordID).Profile)
	}
	if e, err := Load().ProfileByName("x"); err != nil || e.SSH != nil {
		t.Fatalf("x = %+v, %v", e, err)
	}
}

// A queued change replayed against a record another process rewrote with
// "ssh": null leaves it as it is.
func TestSSHReplaySkipsNullSSHRecord(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	conn := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
	mustSave(t, cfg)
	cfg = Load()
	if err := cfg.SetSSHFields(conn.RecordID, "renamed", conn.Database); err != nil {
		t.Fatal(err)
	}
	sf := sshFileOf(t, dir)
	sf.Connections[0].SSH = nil
	data, _ := json.MarshalIndent(&sf, "", "  ")
	publishSSH(t, dir, string(data))
	mustSave(t, cfg)
	if r := recordOf(t, dir, conn.RecordID); r.Name != "" || r.SSH != nil {
		t.Fatalf("record changed: name %q, ssh %v", r.Name, r.SSH)
	}
}

func TestSSHTempsSweptBesideSSHFile(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
	mustSave(t, cfg)
	tmp := filepath.Join(dir, sshFileName+".tmp123")
	os.WriteFile(tmp, []byte("x"), 0o600)
	old := time.Now().Add(-time.Hour)
	os.Chtimes(tmp, old, old)
	Load()
	if exists(tmp) {
		t.Fatal("a stale SSH temp survived Load beside the SSH file")
	}
}

// An SSH name equal to a direct entry's explicit name or its generated
// name, the two differing, is refused.
func TestSSHNameRefusesDirectCustomName(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	d := directConn("direct.example")
	cfg.AddOrUpdate(d)
	s := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
	mustSave(t, cfg)
	path := filepath.Join(dir, "config.json")
	os.WriteFile(path, []byte(strings.Replace(fileText(path), d.GeneratedName(), "custom", 1)), 0o600)
	cfg = Load()
	for _, n := range []string{"custom", d.GeneratedName()} {
		if err := cfg.SetSSHFields(s.RecordID, n, s.Database); !errors.Is(err, ErrProfileAmbiguous) {
			t.Fatalf("SetSSHFields(%q) = %v", n, err)
		}
	}
}

// The queued secret is a copy: the caller dropping its holder after AddSSH
// does not change what Save seals.
func TestSSHQueuedSecretIsACopy(t *testing.T) {
	dir := scratchConfigDir(t)
	cfg := Load()
	h := remembered(SecretDBPassword, "orig")
	conn := mustAddSSH(t, cfg, newSSH("db.internal"), h, nil)
	h.Drop()
	mustSave(t, cfg)
	if db, _ := opened(t, dir, conn.RecordID); db != "orig" {
		t.Fatalf("sealed %q", db)
	}
}

// aliasSetup is a config directory with one saved SSH record and an
// unsaved alias "orders" for it, queued on the returned Config.
func aliasSetup(t *testing.T) (dir string, cfg *Config, conn Connection) {
	dir = scratchConfigDir(t)
	cfg = Load()
	conn = mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
	mustSave(t, cfg)
	cfg = Load()
	if err := cfg.SetProfile(conn.Name, "orders", AllowRead); err != nil {
		t.Fatal(err)
	}
	return dir, cfg, conn
}

func legacyLockPath(dir string) string { return filepath.Join(dir, "config.json.lock") }

func TestSSHAliasUniqueAcrossFiles(t *testing.T) {
	t.Run("memory", func(t *testing.T) {
		scratchConfigDir(t)
		cfg := Load()
		d := directConn("direct.example")
		cfg.AddOrUpdate(d)
		s := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
		if err := cfg.SetProfile(d.GeneratedName(), "prod", AllowRead); err != nil {
			t.Fatal(err)
		}
		if err := cfg.SetProfile(s.Name, "PROD", AllowRead); err == nil {
			t.Fatal("an SSH profile took a direct profile's alias")
		}
		if err := cfg.SetProfile(s.Name, "tunnel", AllowRead); err != nil {
			t.Fatal(err)
		}
		if err := cfg.SetProfile(d.GeneratedName(), "Tunnel", AllowRead); err == nil {
			t.Fatal("a direct profile took an SSH profile's alias")
		}
	})
	for _, first := range []string{"direct", "ssh"} {
		t.Run(first+"_first", func(t *testing.T) {
			dir := scratchConfigDir(t)
			cfg := Load()
			d := directConn("direct.example")
			cfg.AddOrUpdate(d)
			s := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
			mustSave(t, cfg)
			a, b := Load(), Load()
			if err := a.SetProfile(d.GeneratedName(), "orders", AllowRead); err != nil {
				t.Fatal(err)
			}
			if err := b.SetProfile(s.Name, "ORDERS", AllowRead); err != nil {
				t.Fatal(err)
			}
			if first == "ssh" {
				a, b = b, a
			}
			mustSave(t, a)
			var at *AliasTakenError
			if err := b.Save(); !errors.As(err, &at) {
				t.Fatalf("second save = %v, want *AliasTakenError", err)
			}
			again := Load()
			got, err := again.ProfileByName("orders")
			if err != nil || (got.SSH != nil) != (first == "ssh") {
				t.Fatalf("lookup %+v, %v; want the %s profile", got, err, first)
			}
			if n := len(again.Profiles()); n != 1 {
				t.Fatalf("%d profiles", n)
			}
			if first == "direct" && recordOf(t, dir, s.RecordID).Profile != "" {
				t.Fatal("the SSH file kept the refused alias")
			}
		})
	}
}

func TestSSHAliasLocksAndPerFileCap(t *testing.T) {
	t.Run("own_lock", func(t *testing.T) {
		dir := scratchConfigDir(t)
		cfg := Load()
		s := mustAddSSH(t, cfg, newSSH("db.internal"), nil, nil)
		mustSave(t, cfg)
		os.WriteFile(legacyLockPath(dir), []byte("999999 foreign"), 0o600)
		cfg.TouchSSH(s.RecordID)
		start := time.Now()
		mustSave(t, cfg)
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("a touch waited %v on config.json's lock", d)
		}
		if fileText(legacyLockPath(dir)) != "999999 foreign" || !exists(filepath.Join(dir, sshLockName)) {
			t.Fatalf("directory %v", dirNames(dir))
		}
	})
	t.Run("cap", func(t *testing.T) {
		dir := scratchConfigDir(t)
		cfg := Load()
		for i := range MaxSavedConnections {
			cfg.AddOrUpdate(directConn(fmt.Sprint("d", i)))
		}
		t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		named := newSSH("named.internal")
		named.Profile, named.MaxAllow = "kept", AllowRead
		setSSHNow(t, t0)
		mustAddSSH(t, cfg, named, nil, nil)
		var first string
		for i := range MaxSavedConnections + 1 {
			setSSHNow(t, t0.Add(time.Duration(i+1)*time.Minute))
			c := mustAddSSH(t, cfg, newSSH(fmt.Sprint("s", i)), nil, nil)
			if i == 0 {
				first = c.RecordID
			}
		}
		mustSave(t, cfg)
		recs := sshFileOf(t, dir).Connections
		if len(recs) != MaxSavedConnections+1 {
			t.Fatalf("%d SSH records, want %d unnamed and the named one", len(recs), MaxSavedConnections)
		}
		for _, r := range recs {
			if r.ID == first {
				t.Fatal("the oldest unnamed record was kept")
			}
		}
		if n := len(Load().direct()); n != MaxSavedConnections {
			t.Fatalf("%d direct entries", n)
		}
	})
	t.Run("direct_only", func(t *testing.T) {
		dir := scratchConfigDir(t)
		cfg := Load()
		d := directConn("direct.example")
		cfg.AddOrUpdate(d)
		cfg.SetProfile(d.GeneratedName(), "prod", AllowRead)
		mustSave(t, cfg)
		if exists(filepath.Join(dir, sshFileName)) || exists(filepath.Join(dir, sshLockName)) {
			t.Fatalf("a direct save touched the SSH file: %v", dirNames(dir))
		}
	})
}

func TestAliasCommitLegacyLockContention(t *testing.T) {
	t.Run("busy", func(t *testing.T) {
		dir, cfg, conn := aliasSetup(t)
		cmd, r := startHelper(t, "legacylock", filepath.Join(dir, "config.json"), "1m")
		if line := helperLine(t, cmd, r, "helper never locked"); line != "locked" {
			t.Fatalf("helper: %q", line)
		}
		setAliasDeadline(t, 300*time.Millisecond)
		before := fileText(filepath.Join(dir, sshFileName))
		start := time.Now()
		if err := cfg.Save(); !errors.Is(err, ErrSettingsBusy) {
			t.Fatalf("Save = %v, want ErrSettingsBusy", err)
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("gave up after %v", d)
		}
		if fileText(filepath.Join(dir, sshFileName)) != before || recordOf(t, dir, conn.RecordID).Profile != "" {
			t.Fatal("the alias was committed under another's lock")
		}
	})
	t.Run("waits", func(t *testing.T) {
		dir, cfg, conn := aliasSetup(t)
		cmd, r := startHelper(t, "legacylock", filepath.Join(dir, "config.json"), "500ms")
		if line := helperLine(t, cmd, r, "helper never locked"); line != "locked" {
			t.Fatalf("helper: %q", line)
		}
		mustSave(t, cfg)
		if line := helperLine(t, cmd, r, "helper never released"); line != "released <nil>" {
			t.Fatalf("helper: %q", line)
		}
		if recordOf(t, dir, conn.RecordID).Profile != "orders" {
			t.Fatal("alias not saved")
		}
	})
	// The lock is taken over between the try and the rename: the final
	// re-check must refuse the rename.
	t.Run("stolen", func(t *testing.T) {
		dir, cfg, conn := aliasSetup(t)
		lock, pid := legacyLockPath(dir), strconv.Itoa(os.Getpid())+" "
		stolen := false
		setFSStep(t, func(step, name string) error {
			if name != sshFileName {
				return nil
			}
			switch step {
			case "rename":
				if !stolen {
					stolen = true
					os.Remove(lock)
					cmd, r := startHelper(t, "legacylock", filepath.Join(dir, "config.json"), "1m")
					if line := helperLine(t, cmd, r, "helper never locked"); line != "locked" {
						t.Errorf("helper: %q", line)
					}
				}
			case "renamed":
				if b, err := os.ReadFile(lock); err == nil && !strings.HasPrefix(string(b), pid) {
					t.Errorf("renamed while another process held config.json's lock (%q)", b)
				}
			}
			return nil
		})
		setAliasDeadline(t, time.Second)
		if err := cfg.Save(); !errors.Is(err, ErrSettingsBusy) {
			t.Fatalf("Save = %v, want ErrSettingsBusy", err)
		}
		if !stolen || recordOf(t, dir, conn.RecordID).Profile != "" {
			t.Fatal("the alias was committed after the lock was lost")
		}
	})
}

func TestAliasCommitRemainingDeadline(t *testing.T) {
	t.Run("ssh_lock_held", func(t *testing.T) {
		dir, cfg, _ := aliasSetup(t)
		cmd, r := startHelper(t, "lock", dir, sshLockName)
		if line := helperLine(t, cmd, r, "helper never locked"); line != "locked <nil>" {
			t.Fatalf("helper: %q", line)
		}
		setAliasDeadline(t, 400*time.Millisecond)
		start := time.Now()
		if err := cfg.Save(); !errors.Is(err, ErrSettingsBusy) {
			t.Fatalf("Save = %v, want ErrSettingsBusy", err)
		}
		if d := time.Since(start); d < 400*time.Millisecond || d > 2*time.Second {
			t.Fatalf("gave up after %v, want the 400ms deadline", d)
		}
		if exists(legacyLockPath(dir)) {
			t.Fatal("config.json's lock left behind")
		}
	})
	t.Run("wait_marker", func(t *testing.T) {
		dir, cfg, conn := aliasSetup(t)
		marker := legacyLockPath(dir) + ".wait"
		os.WriteFile(marker, nil, 0o600)
		setAliasDeadline(t, 300*time.Millisecond)
		if err := cfg.Save(); !errors.Is(err, ErrSettingsBusy) {
			t.Fatalf("Save under a fresh waiter = %v, want ErrSettingsBusy", err)
		}
		old := time.Now().Add(-5 * time.Second)
		os.Chtimes(marker, old, old)
		mustSave(t, cfg)
		if recordOf(t, dir, conn.RecordID).Profile != "orders" || exists(marker) {
			t.Fatalf("after a stale waiter: directory %v", dirNames(dir))
		}
	})
}

func TestAliasCommitBreaksStaleLegacyLock(t *testing.T) {
	dir, cfg, conn := aliasSetup(t)
	lock := legacyLockPath(dir)
	os.WriteFile(lock, []byte("999999 foreign"), 0o600)
	setAliasDeadline(t, 300*time.Millisecond)
	if err := cfg.Save(); !errors.Is(err, ErrSettingsBusy) {
		t.Fatalf("Save under a fresh foreign lock = %v, want ErrSettingsBusy", err)
	}
	if fileText(lock) != "999999 foreign" {
		t.Fatal("a fresh lock was broken")
	}
	old := time.Now().Add(-11 * time.Second)
	os.Chtimes(lock, old, old)
	os.WriteFile(lock+".break", []byte("999998 breaker"), 0o600)
	if err := cfg.Save(); !errors.Is(err, ErrSettingsBusy) {
		t.Fatalf("Save under a fresh lock.break = %v, want ErrSettingsBusy", err)
	}
	if fileText(lock) != "999999 foreign" || fileText(lock+".break") != "999998 breaker" {
		t.Fatal("broke a lock another process is breaking")
	}
	os.Chtimes(lock+".break", old, old)
	mustSave(t, cfg)
	if recordOf(t, dir, conn.RecordID).Profile != "orders" || exists(lock) || exists(lock+".break") {
		t.Fatalf("after a stale lock: directory %v", dirNames(dir))
	}
}

// setLegacyNow makes the legacy lock's clock fn.
func setLegacyNow(t *testing.T, fn func() time.Time) {
	old := legacyNow
	legacyNow = fn
	t.Cleanup(func() { legacyNow = old })
}

// Each leg defeats one clause of the final check, the others still passing:
// the lock's age by the clock alone, its token with the mtime restored, its
// file with the token and mtime copied, its mtime alone moved back.
func TestAliasCommitLockLostAtPublication(t *testing.T) {
	for _, leg := range []string{"age", "token", "file", "mtime"} {
		t.Run(leg, func(t *testing.T) {
			dir, cfg, conn := aliasSetup(t)
			lock := legacyLockPath(dir)
			renames, renamed := 0, 0
			aged := false
			setLegacyNow(t, func() time.Time {
				if aged {
					aged = false
					return time.Now().Add(9 * time.Second)
				}
				return time.Now()
			})
			setFSStep(t, func(step, name string) error {
				if name != sshFileName {
					return nil
				}
				switch step {
				case "rename":
					renames++
					if renames > 1 {
						return nil
					}
					fi, _ := os.Stat(lock)
					switch leg {
					case "age":
						aged = true
					case "token":
						os.WriteFile(lock, []byte("999999 other"), 0o600)
						os.Chtimes(lock, fi.ModTime(), fi.ModTime())
						go func() {
							time.Sleep(100 * time.Millisecond)
							os.Remove(lock)
						}()
					case "file":
						b, _ := os.ReadFile(lock)
						os.Remove(lock)
						os.WriteFile(lock, b, 0o600)
						os.Chtimes(lock, fi.ModTime(), fi.ModTime())
						go func() { // the copy is not this commit's to release
							time.Sleep(100 * time.Millisecond)
							os.Remove(lock)
						}()
					case "mtime":
						back := fi.ModTime().Add(-time.Second)
						os.Chtimes(lock, back, back)
					}
				case "renamed":
					renamed++
				}
				return nil
			})
			mustSave(t, cfg)
			if renames != 2 || renamed != 1 {
				t.Fatalf("%d renames tried, %d done; want the first refused", renames, renamed)
			}
			if recordOf(t, dir, conn.RecordID).Profile != "orders" || exists(lock) {
				t.Fatalf("directory %v", dirNames(dir))
			}
		})
	}
}

func TestAliasRaceAfterFinalCheckRefusedAtLookup(t *testing.T) {
	t.Run("config", func(t *testing.T) {
		dir := scratchConfigDir(t)
		cfg := Load()
		d := directConn("direct.example")
		cfg.AddOrUpdate(d)
		cfg.SetProfile(d.GeneratedName(), "dup", AllowRead)
		c := newSSH("db.internal")
		c.Profile, c.MaxAllow = "other", AllowRead
		mustAddSSH(t, cfg, c, nil, nil)
		mustSave(t, cfg)
		// Two commits raced past the final check: both files hold the alias.
		publishSSH(t, dir, strings.Replace(fileText(filepath.Join(dir, sshFileName)), `"other"`, `"DUP"`, 1))

		if _, err := Load().ProfileByName("dup"); !errors.Is(err, ErrProfileAmbiguous) {
			t.Fatalf("Load lookup = %v, want ErrProfileAmbiguous", err)
		}
		md, err := LoadMetadata()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := md.ProfileByName("DUP"); !errors.Is(err, ErrProfileAmbiguous) {
			t.Fatalf("metadata lookup = %v, want ErrProfileAmbiguous", err)
		}
	})
}

func TestReauthorizeThenCLIAliasLookup(t *testing.T) {
	t.Run("config", func(t *testing.T) {
		dir := scratchConfigDir(t)
		cfg := Load()
		c := newSSH("db.internal")
		c.Profile, c.MaxAllow = "tunnel", AllowWrite
		conn := mustAddSSH(t, cfg, c, remembered(SecretDBPassword, "old"), nil)
		mustSave(t, cfg)
		stale := Load()
		cfg = Load()
		snap, ok := cfg.SSHSnapshot(conn.RecordID)
		if !ok {
			t.Fatal("no snapshot")
		}
		intent := newSSH("db.internal")
		intent.SSH.Port = 2222
		ran := false
		nc, err := reauthorize(cfg, snap, intent, remembered(SecretDBPassword, "new"), nil, func() error { ran = true; return nil })
		if err != nil || !ran {
			t.Fatalf("Reauthorize = %v (precheck ran %v)", err, ran)
		}
		if nc.RecordID == conn.RecordID || nc.Profile != "tunnel" || nc.MaxAllow != AllowWrite || nc.SSH.Port != 2222 {
			t.Fatalf("new record %+v", nc)
		}
		md, err := LoadMetadata()
		if err != nil {
			t.Fatal(err)
		}
		if got, err := md.ProfileByName("tunnel"); err != nil || got.RecordID != nc.RecordID {
			t.Fatalf("CLI lookup = %s, %v; want %s", got.RecordID, err, nc.RecordID)
		}
		if db, _ := opened(t, dir, nc.RecordID); db != "new" {
			t.Fatalf("opened %q", db)
		}

		before := fileText(filepath.Join(dir, sshFileName))
		if _, err := reauthorize(cfg, snap, intent, nil, nil, nil); err == nil {
			t.Fatal("a stale snapshot reauthorized")
		}
		if fileText(filepath.Join(dir, sshFileName)) != before {
			t.Fatal("a refused reauthorization wrote")
		}
		stale.TouchSSH(conn.RecordID)
		mustSave(t, stale)
		if recs := sshFileOf(t, dir).Connections; len(recs) != 1 || recs[0].ID != nc.RecordID {
			t.Fatalf("a stale touch revived the old record: %+v", recs)
		}
	})
}

// A stale lock is not broken once it is refreshed after the outer check,
// nor while another process holds lock.break.
func TestAliasCommitBreakRechecks(t *testing.T) {
	t.Run("refreshed", func(t *testing.T) {
		dir, cfg, _ := aliasSetup(t)
		lock := legacyLockPath(dir)
		os.WriteFile(lock, []byte("999999 foreign"), 0o600)
		old := time.Now().Add(-11 * time.Second)
		os.Chtimes(lock, old, old)
		refreshed := false
		setLegacyNow(t, func() time.Time {
			if !refreshed {
				refreshed = true
				now := time.Now()
				os.Chtimes(lock, now, now) // after the outer stat
			}
			return time.Now()
		})
		setAliasDeadline(t, 300*time.Millisecond)
		if err := cfg.Save(); !errors.Is(err, ErrSettingsBusy) {
			t.Fatalf("Save = %v, want ErrSettingsBusy", err)
		}
		if !refreshed || fileText(lock) != "999999 foreign" {
			t.Fatal("a refreshed lock was broken")
		}
	})
	t.Run("break_held", func(t *testing.T) {
		dir, cfg, _ := aliasSetup(t)
		lock := legacyLockPath(dir)
		os.WriteFile(lock, []byte("999999 foreign"), 0o600)
		old := time.Now().Add(-11 * time.Second)
		os.Chtimes(lock, old, old)
		os.WriteFile(lock+".break", []byte("999998 breaker"), 0o600)
		setAliasDeadline(t, 300*time.Millisecond)
		if err := cfg.Save(); !errors.Is(err, ErrSettingsBusy) {
			t.Fatalf("Save = %v, want ErrSettingsBusy", err)
		}
		if fileText(lock) != "999999 foreign" || fileText(lock+".break") != "999998 breaker" {
			t.Fatal("broke a lock another process is breaking")
		}
	})
}

// A denied create with no lock file there is not contention: reported at
// once, not as settings busy after the deadline.
func TestAliasCommitLegacyLockDenied(t *testing.T) {
	_, cfg, _ := aliasSetup(t)
	setFSStep(t, func(step, name string) error {
		if step == "legacylock" {
			return fs.ErrPermission
		}
		return nil
	})
	setAliasDeadline(t, 2*time.Second)
	start := time.Now()
	if err := cfg.Save(); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("Save = %v, want the permission error", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("reported after %v", d)
	}
}

// replaceFile replaces path by a new file holding data: never the same
// file id, as a remove and re-create may be.
func replaceFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path+".new", []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
}

// A legacy lock replaced between its check and its delete survives the
// stale break and the release; a fresh lock.break taken by another breaker
// makes an acquire stand back.
func TestLegacyLockReplacedBeforeDelete(t *testing.T) {
	t.Run("break", func(t *testing.T) {
		dir, cfg, _ := aliasSetup(t)
		lock := legacyLockPath(dir)
		os.WriteFile(lock, []byte("999999 foreign"), 0o600)
		old := time.Now().Add(-11 * time.Second)
		os.Chtimes(lock, old, old)
		calls := 0
		setLegacyNow(t, func() time.Time {
			if calls++; calls == 2 { // the recheck under lock.break, after its stat
				replaceFile(t, lock, "999998 new")
			}
			return time.Now()
		})
		setAliasDeadline(t, 300*time.Millisecond)
		if err := cfg.Save(); !errors.Is(err, ErrSettingsBusy) {
			t.Fatalf("Save = %v, want ErrSettingsBusy", err)
		}
		if fileText(lock) != "999998 new" || exists(lock+".break") {
			t.Fatalf("lock %q; directory %v", fileText(lock), dirNames(dir))
		}
	})
	t.Run("wait", func(t *testing.T) {
		dir, cfg, _ := aliasSetup(t)
		wait := legacyLockPath(dir) + ".wait"
		os.WriteFile(wait, []byte("stale"), 0o600)
		old := time.Now().Add(-time.Hour)
		os.Chtimes(wait, old, old)
		calls := 0
		setLegacyNow(t, func() time.Time {
			if calls++; calls == 1 { // the .wait age check
				replaceFile(t, wait, "new")
			}
			return time.Now()
		})
		cfg.Save()
		if fileText(wait) != "new" {
			t.Fatalf("directory %v", dirNames(dir))
		}
	})
	t.Run("own_break", func(t *testing.T) {
		dir, cfg, _ := aliasSetup(t)
		lock := legacyLockPath(dir)
		os.WriteFile(lock, []byte("999999 foreign"), 0o600)
		old := time.Now().Add(-11 * time.Second)
		os.Chtimes(lock, old, old)
		calls := 0
		setLegacyNow(t, func() time.Time {
			if calls++; calls == 2 { // the recheck under our lock.break
				replaceFile(t, lock+".break", "999998 other")
			}
			return time.Now()
		})
		setAliasDeadline(t, 300*time.Millisecond)
		if err := cfg.Save(); !errors.Is(err, ErrSettingsBusy) {
			t.Fatalf("Save = %v, want ErrSettingsBusy", err)
		}
		if fileText(lock+".break") != "999998 other" {
			t.Fatalf("directory %v", dirNames(dir))
		}
	})
	t.Run("release", func(t *testing.T) {
		dir, cfg, _ := aliasSetup(t)
		lock := legacyLockPath(dir)
		replaced := false
		setFSStep(t, func(step, name string) error {
			if step == "unlock" && !replaced {
				replaced = true
				replaceFile(t, lock, "999998 other")
			}
			return nil
		})
		mustSave(t, cfg)
		if fileText(lock) != "999998 other" {
			t.Fatal("release deleted another process's lock")
		}
	})
	t.Run("fresh_break", func(t *testing.T) {
		dir, cfg, _ := aliasSetup(t)
		lock := legacyLockPath(dir)
		os.WriteFile(lock+".break", []byte("999998 breaker"), 0o600)
		setAliasDeadline(t, 300*time.Millisecond)
		if err := cfg.Save(); !errors.Is(err, ErrSettingsBusy) {
			t.Fatalf("Save = %v, want ErrSettingsBusy", err)
		}
		if exists(lock) || fileText(lock+".break") != "999998 breaker" {
			t.Fatalf("directory %v", dirNames(dir))
		}
	})
}

// reauthorize is a Re-authorize on one goroutine: BeginReauthorize, Run
// and EndReauthorize.
func reauthorize(c *Config, old SSHRecordSnapshot, intent Connection, db, ssh *SecretHolder, precheck func() error) (Connection, error) {
	j, err := c.BeginReauthorize(old, intent, db, ssh, precheck)
	if err != nil {
		return Connection{}, err
	}
	j.Run()
	return c.EndReauthorize(j)
}
