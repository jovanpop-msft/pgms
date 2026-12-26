package config

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/radix29/gokit/secret"
)

var testKey = bytes.Repeat([]byte{0x42}, 32)

// sealed is c's route_auth and, when given, its sealed secrets.
func sealed(t *testing.T, c *Connection, dbPassword, sshSecret string) SSHSeals {
	t.Helper()
	r := RouteOf(c)
	var s SSHSeals
	var err error
	if s.RouteAuth, err = SealRoute(testKey, c.RecordID, r); err != nil {
		t.Fatal(err)
	}
	if dbPassword != "" {
		s.Password, _ = SealSecret(testKey, SecretDBPassword, c.RecordID, r, []byte(dbPassword))
	}
	if sshSecret != "" {
		kind := SecretSSHPassword
		if c.SSH.Auth == SSHAuthKey {
			kind = SecretSSHPassphrase
		}
		s.SSHSecret, _ = SealSecret(testKey, kind, c.RecordID, r, []byte(sshSecret))
	}
	return s
}

// tamper flips one character of a v2: seal's ciphertext.
func tamper(s string) string {
	b := []byte(s)
	i := len(b) / 2
	if b[i] == 'A' {
		b[i] = 'B'
	} else {
		b[i] = 'A'
	}
	return string(b)
}

func TestRouteSealEncodingUnambiguous(t *testing.T) {
	r := Route{SSHToken: "b", SSHUser: "u", SSHAuth: "agent", DBHost: "h", DBPort: "5432", DBUser: "d", SSLMode: "require"}
	want, _ := hex.DecodeString("0000000d" + hex.EncodeToString([]byte("pgms-route-v1")) +
		"00000002" + hex.EncodeToString([]byte("id")) +
		"0000000162" + "0000000175" + "00000005" + hex.EncodeToString([]byte("agent")) + "00000000" +
		"0000000168" + "00000004" + hex.EncodeToString([]byte("5432")) + "0000000164" +
		"00000007" + hex.EncodeToString([]byte("require")) + "00000000" + "00000000")
	if got := routeAAD(purposeRoute, "id", r); !bytes.Equal(got, want) {
		t.Fatalf("AAD\n got %x\nwant %x", got, want)
	}
	// Equal under a NUL join: "a\x00b" + "c" and "a" + "b\x00c".
	a := Route{SSHUser: "a\x00b", DBHost: "c"}
	b := Route{SSHUser: "a", DBHost: "b\x00c"}
	if bytes.Equal(routeAAD(purposeRoute, "id", a), routeAAD(purposeRoute, "id", b)) {
		t.Fatal("NUL-colliding tuples give one AAD")
	}
	s, err := SealRoute(testKey, "id", a)
	if err != nil || !strings.HasPrefix(s, "v2:") {
		t.Fatalf("SealRoute = %q, %v", s, err)
	}
	if !openRoute(testKey, "id", a, s) || openRoute(testKey, "id", b, s) {
		t.Fatal("a route seal opened under the colliding tuple, or not under its own")
	}
}

func TestSSHSealStates(t *testing.T) {
	authorize := func(c *Connection, s SSHSeals) SSHState { return AuthorizeRoute(testKey, c, s) }
	t.Run("valid", func(t *testing.T) {
		c := sshConn()
		if got := authorize(c, sealed(t, c, "", "")); got != SSHStateValid {
			t.Fatalf("state %q", got)
		}
	})
	t.Run("ssh_absent", func(t *testing.T) {
		c := sshConn()
		s := sealed(t, c, "", "")
		c.SSH = nil
		if got := authorize(c, s); got != SSHStateInvalid {
			t.Fatalf("state %q", got)
		}
	})
	t.Run("method_inconsistent", func(t *testing.T) {
		c := sshConn()
		s := sealed(t, c, "", "")
		c.SSH.Auth = SSHAuthKey
		if got := authorize(c, s); got != SSHStateInvalid {
			t.Fatalf("state %q", got)
		}
	})
	t.Run("agent_with_secret", func(t *testing.T) {
		c := sshConn()
		c.SSH.Auth = SSHAuthAgent
		s := sealed(t, c, "", "")
		s.SSHSecret, _ = SealSecret(testKey, SecretSSHPassword, c.RecordID, RouteOf(c), []byte("x"))
		if got := authorize(c, s); got != SSHStateInvalid {
			t.Fatalf("state %q", got)
		}
	})
	t.Run("route_auth_missing", func(t *testing.T) {
		if got := authorize(sshConn(), SSHSeals{}); got != SSHStateNotAuthorized {
			t.Fatalf("state %q", got)
		}
	})
	t.Run("route_auth_tampered", func(t *testing.T) {
		c := sshConn()
		s := sealed(t, c, "", "")
		s.RouteAuth = tamper(s.RouteAuth)
		if got := authorize(c, s); got != SSHStateNotAuthorized {
			t.Fatalf("state %q", got)
		}
	})
	t.Run("v1_value", func(t *testing.T) {
		c := sshConn()
		s := sealed(t, c, "", "")
		s.Password = "v1:AAAA"
		if got := authorize(c, s); got != SSHStateNotAuthorized {
			t.Fatalf("state %q", got)
		}
	})
	t.Run("bare_v2", func(t *testing.T) {
		for _, field := range []string{"ssh_secret", "password"} {
			c := sshConn()
			s := sealed(t, c, "", "")
			if field == "password" {
				s.Password = "v2:"
			} else {
				s.SSHSecret = "v2:"
			}
			if db, ssh, st := OpenCredentials(testKey, c, s); st != SSHStateNotAuthorized || db != nil || ssh != nil {
				t.Errorf("%s v2: opened: %v, %v, %q", field, db, ssh, st)
			}
		}
	})
	t.Run("bound_fields", func(t *testing.T) {
		edits := map[string]func(c *Connection){
			"ssh_host":         func(c *Connection) { c.SSH.Host = "evil.example.com" },
			"ssh_port":         func(c *Connection) { c.SSH.Port = 2222 },
			"ssh_user":         func(c *Connection) { c.SSH.User = "root" },
			"ssh_auth":         func(c *Connection) { c.SSH.Auth = SSHAuthAgent },
			"key_file":         func(c *Connection) { c.SSH.Auth, c.SSH.KeyFile = SSHAuthKey, keyPath("id_rsa") },
			"db_host":          func(c *Connection) { c.Host = "evil" },
			"db_port":          func(c *Connection) { c.Port = 5433 },
			"db_user":          func(c *Connection) { c.User = "postgres" },
			"sslmode":          func(c *Connection) { c.SSLMode = "disable" },
			"sslrootcert":      func(c *Connection) { c.SSLRootCert = "system" },
			"extra_properties": func(c *Connection) { c.ExtraProperties = "search_path=evil" },
		}
		for name, edit := range edits {
			c := sshConn()
			s := sealed(t, c, "", "")
			edit(c)
			if got := authorize(c, s); got != SSHStateNotAuthorized {
				t.Errorf("%s changed: state %q", name, got)
			}
		}
	})
	t.Run("key_file_bound", func(t *testing.T) {
		c := sshConn()
		c.SSH.Auth, c.SSH.KeyFile = SSHAuthKey, keyPath("id_rsa")
		s := sealed(t, c, "", "")
		c.SSH.KeyFile = keyPath("id_ed25519")
		if got := authorize(c, s); got != SSHStateNotAuthorized {
			t.Fatalf("state %q", got)
		}
	})
	t.Run("id_bound", func(t *testing.T) {
		c := sshConn()
		s := sealed(t, c, "", "")
		c.RecordID = "other-record"
		if got := authorize(c, s); got != SSHStateNotAuthorized {
			t.Fatalf("a seal opened on another record of the same route: %q", got)
		}
	})
	t.Run("canonical_equivalent", func(t *testing.T) {
		c := sshConn()
		c.Host, c.SSH.Port = "2001:DB8::0:1", 0
		NormalizeSSH(c)
		s := sealed(t, c, "", "")
		d := sshConn()
		d.Host, d.SSH.Port = "2001:db8:0::1", 22
		NormalizeSSH(d)
		if got := authorize(d, s); got != SSHStateValid {
			t.Fatalf("state %q", got)
		}
	})
	t.Run("database_only_change", func(t *testing.T) {
		c := sshConn()
		s := sealed(t, c, "pw", "")
		c.Database, c.Name = "other", "renamed"
		if got := authorize(c, s); got != SSHStateValid {
			t.Fatalf("state %q", got)
		}
		if db, _, st := OpenCredentials(testKey, c, s); st != SSHStateNoSecretSaved || string(db.Value()) != "pw" {
			t.Fatalf("OpenCredentials: %v, %q", db, st)
		}
	})
	t.Run("purpose_label", func(t *testing.T) {
		c := sshConn()
		c.SSH.Auth, c.SSH.KeyFile = SSHAuthKey, keyPath("id_rsa")
		s := sealed(t, c, "", "")
		// An SSH-password seal in a key record's ssh_secret: the label differs.
		s.SSHSecret, _ = SealSecret(testKey, SecretSSHPassword, c.RecordID, RouteOf(c), []byte("x"))
		if _, ssh, st := OpenCredentials(testKey, c, s); st != SSHStateNotAuthorized || ssh != nil {
			t.Fatalf("a password seal opened as a passphrase: %q", st)
		}
		s.SSHSecret, _ = SealSecret(testKey, SecretDBPassword, c.RecordID, RouteOf(c), []byte("x"))
		if _, ssh, st := OpenCredentials(testKey, c, s); st != SSHStateNotAuthorized || ssh != nil {
			t.Fatalf("a DB password seal opened as a passphrase: %q", st)
		}
	})
	t.Run("remember_clear_reseal", func(t *testing.T) {
		c := sshConn()
		s := sealed(t, c, "", "first")
		if _, ssh, st := OpenCredentials(testKey, c, s); st != SSHStateValid || string(ssh.Value()) != "first" {
			t.Fatalf("remembered: %q", st)
		}
		s.SSHSecret = ""
		if _, ssh, st := OpenCredentials(testKey, c, s); st != SSHStateNoSecretSaved || ssh != nil {
			t.Fatalf("cleared: %q", st)
		}
		s.SSHSecret, _ = SealSecret(testKey, SecretSSHPassword, c.RecordID, RouteOf(c), []byte("second"))
		if _, ssh, st := OpenCredentials(testKey, c, s); st != SSHStateValid || string(ssh.Value()) != "second" {
			t.Fatalf("resealed: %q", st)
		}
	})
}

func TestSSHCredentialOpeningStages(t *testing.T) {
	t.Run("primitive", func(t *testing.T) {
		for _, broken := range []string{"password", "ssh_secret"} {
			c := sshConn()
			s := sealed(t, c, "dbpw", "sshpw")
			if broken == "password" {
				s.Password = tamper(s.Password)
			} else {
				s.SSHSecret = tamper(s.SSHSecret)
			}
			db, ssh, st := OpenCredentials(testKey, c, s)
			if st != SSHStateNotAuthorized || db != nil || ssh != nil {
				t.Errorf("%s broken: %v, %v, %q; want nothing and route-not-authorized", broken, db, ssh, st)
			}
		}
		c := sshConn()
		db, ssh, st := OpenCredentials(testKey, c, sealed(t, c, "", "sshpw"))
		if st != SSHStateValid || db != nil || string(ssh.Value()) != "sshpw" || ssh.Kind() != SecretSSHPassword {
			t.Fatalf("never-saved DB password: %v, %v, %q", db, ssh, st)
		}
		for _, auth := range []SSHAuth{SSHAuthKey, SSHAuthAgent} {
			c := sshConn()
			c.SSH.Auth = auth
			if auth == SSHAuthKey {
				c.SSH.KeyFile = keyPath("id_ed25519")
			}
			if db, ssh, st := OpenCredentials(testKey, c, sealed(t, c, "", "")); st != SSHStateValid || db != nil || ssh != nil {
				t.Errorf("%s auth, nothing saved: %v, %v, %q; want valid", auth, db, ssh, st)
			}
		}
	})
	t.Run("load", sshLoadOpensNoSeal)
}

func TestSSHFirstSaveCreatesKey(t *testing.T) {
	t.Run("primitive", func(t *testing.T) {
		p, dir := privateDir(t)
		key, err := p.CreateKeyIfAbsent(false)
		if err != nil || len(key) != secret.KeySize {
			t.Fatalf("CreateKeyIfAbsent = %x, %v", key, err)
		}
		path := filepath.Join(dir, keyFileName)
		if got, err := secret.ReadKey(path); err != nil || !bytes.Equal(got, key) {
			t.Fatalf("secret.ReadKey = %x, %v", got, err)
		}
		if got, err := loadOrCreateKey(dir); err != nil || !bytes.Equal(got, key) {
			t.Fatalf("loadOrCreateKey = %x, %v", got, err)
		}
		if again, err := p.CreateKeyIfAbsent(true); err != nil || !bytes.Equal(again, key) {
			t.Fatalf("second call = %x, %v", again, err)
		}
		p2, _ := privateDir(t)
		if other, err := p2.CreateKeyIfAbsent(false); err != nil || bytes.Equal(other, key) || bytes.Equal(key, make([]byte, secret.KeySize)) {
			t.Fatalf("keys %x and %x, %v: want two random keys", key, other, err)
		}
		if names := dirNames(dir); !slices.Equal(names, []string{keyFileName}) {
			t.Fatalf("directory holds %v", names)
		}
		if _, err := p.OpenPrivate(keyFileName); err != nil {
			t.Fatalf("key not private: %v", err)
		}
		if runtime.GOOS != "windows" {
			if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
				t.Fatalf("mode %v", fi.Mode().Perm())
			}
		}
		t.Run("temp_swapped", func(t *testing.T) {
			p, dir := privateDir(t)
			setFSStep(t, func(s, name string) error {
				if s == "link" {
					for _, n := range dirNames(dir) {
						os.Rename(filepath.Join(dir, n), filepath.Join(dir, "aside"))
						writePrivate(t, p, n, strings.Repeat("x", secret.KeySize))
					}
				}
				return nil
			})
			if key, err := p.CreateKeyIfAbsent(false); err == nil {
				t.Fatalf("a swapped temp became the key: %x", key)
			}
			if exists(filepath.Join(dir, keyFileName)) {
				t.Fatal("pgms.key created from a swapped temp")
			}
		})
		// Another creator publishes first: its key is adopted, unchanged.
		t.Run("link_lost", func(t *testing.T) {
			p, dir := privateDir(t)
			winner := strings.Repeat("w", secret.KeySize)
			setFSStep(t, func(s, name string) error {
				if s == "link" {
					writePrivate(t, p, keyFileName, winner)
				}
				return nil
			})
			if key, err := p.CreateKeyIfAbsent(false); err != nil || string(key) != winner {
				t.Fatalf("CreateKeyIfAbsent after losing the race = %x, %v", key, err)
			}
			if b, _ := os.ReadFile(filepath.Join(dir, keyFileName)); string(b) != winner || len(dirNames(dir)) != 1 {
				t.Fatalf("pgms.key %q, directory %v; want the winner's key alone", b, dirNames(dir))
			}
		})
		t.Run("wrong_size", func(t *testing.T) {
			p, _ := privateDir(t)
			writePrivate(t, p, keyFileName, "short")
			var ks *secret.KeySizeError
			if _, err := p.ReadKey(); !errors.As(err, &ks) || ks.Size != 5 {
				t.Fatalf("ReadKey of a 5-byte key = %v", err)
			}
		})
	})
	t.Run("save", sshFirstSaveCreatesKey)
}

func TestSSHConcurrentFirstSavesOneKey(t *testing.T) {
	t.Run("primitive", func(t *testing.T) {
		_, dir := privateDir(t)
		jobs := []string{"createkey", "createkey", "legacykey", "createkey", "legacykey", "createkey"}
		type helper struct {
			job  string
			line func() string
		}
		var hs []helper
		for _, job := range jobs {
			cmd, r := startHelper(t, job, dir, "")
			hs = append(hs, helper{job, func() string { return helperLine(t, cmd, r, job+" helper never answered") }})
		}
		var keys []string
		for _, h := range hs {
			hexKey, errText, _ := strings.Cut(h.line(), " ")
			if errText != "<nil>" || len(hexKey) != 2*secret.KeySize {
				t.Fatalf("%s: key %q, error %s", h.job, hexKey, errText)
			}
			keys = append(keys, hexKey)
		}
		for _, k := range keys {
			if k != keys[0] {
				t.Fatalf("helpers ended with different keys: %v", keys)
			}
		}
		if b, _ := os.ReadFile(filepath.Join(dir, keyFileName)); hex.EncodeToString(b) != keys[0] {
			t.Fatal("pgms.key is not the key the helpers sealed with")
		}
	})
	t.Run("save", sshConcurrentFirstSaves)
}

func TestSSHMissingKeyWithSealsFailsClosed(t *testing.T) {
	t.Run("primitive", func(t *testing.T) {
		p, dir := privateDir(t)
		c := sshConn()
		s := sealed(t, c, "", "") // a synthetic v2: seal under a key now gone
		_, err := p.CreateKeyIfAbsent(true)
		var km *KeyMissingError
		if !errors.As(err, &km) {
			t.Fatalf("CreateKeyIfAbsent = %v, want *KeyMissingError", err)
		}
		if names := dirNames(dir); len(names) != 0 {
			t.Fatalf("directory holds %v", names)
		}
		other := bytes.Repeat([]byte{1}, 32)
		if got := AuthorizeRoute(other, c, s); got != SSHStateNotAuthorized {
			t.Fatalf("state under another key %q", got)
		}
	})
	t.Run("load", sshMissingKeyLoad)
}

// leaks reports whether out shows canary as text, hex or decimal bytes.
func leaks(out, canary string) bool {
	dec := fmt.Sprint([]byte(canary))
	return strings.Contains(out, canary) || strings.Contains(out, fmt.Sprintf("%x", canary)) || strings.Contains(out, dec[1:len(dec)-1])
}

func TestSSHSecretCanary(t *testing.T) {
	t.Run("holder", func(t *testing.T) {
		const canary = "CANARY-7f3a9e"
		h := NewSecret(SecretSSHPassword, []byte(canary), true)
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d"} {
			for _, v := range []any{h, *h, []any{h}, struct{ H *SecretHolder }{h}, struct{ h *SecretHolder }{h}} {
				if out := fmt.Sprintf(verb, v); leaks(out, canary) {
					t.Errorf("%s of %T shows the secret: %s", verb, v, out)
				}
			}
		}
		for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
			if a, b := fmt.Sprintf(verb, h), fmt.Sprintf(verb, *h); a != "[redacted]" || b != "[redacted]" {
				t.Errorf("%s shows %q, %q; want [redacted]", verb, a, b)
			}
		}
		if h.String() != "[redacted]" || h.GoString() != "[redacted]" {
			t.Errorf("String %q, GoString %q", h.String(), h.GoString())
		}
		if string(h.Value()) != canary || h.Kind() != SecretSSHPassword || !h.Remember() {
			t.Fatal("holder lost its value or metadata")
		}
		v := h.Value()
		h.Drop()
		if strings.Trim(string(v), "\x00") != "" || h.Value() != nil {
			t.Fatalf("Drop left %q, %q", v, h.Value())
		}

		c := sshConn()
		c.SSHState = SSHStateNotAuthorized
		c.SSH.KeyFile = canary
		c.RecordID = canary + "-id"
		b, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		for _, leak := range []string{canary, "bastion.example.com", "jump", string(SSHStateNotAuthorized)} {
			if strings.Contains(string(b), leak) {
				t.Errorf("config.json encoding carries runtime SSH state %q: %s", leak, b)
			}
		}
	})
	t.Run("effective_tls", func(t *testing.T) {
		const canary = "CANARY-5b1d0c"
		eff := EffectiveTLS{Mode: "verify-full", Password: NewSecret(SecretDBPassword, []byte(canary), false),
			SSLPassword: NewSecret(SecretSSLPassword, []byte(canary), false)}
		nested := struct{ eff EffectiveTLS }{eff} // fmt calls no method of an unexported field
		b, err := json.Marshal(eff)
		if err != nil {
			t.Fatal(err)
		}
		outs := []string{string(b)}
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%d", "%x"} {
			outs = append(outs, fmt.Sprintf(verb, eff), fmt.Sprintf(verb, &eff), fmt.Sprintf(verb, nested))
		}
		for _, out := range outs {
			if leaks(out, canary) {
				t.Errorf("EffectiveTLS shows the secret: %s", out)
			}
		}
		if string(eff.Password.Value()) != canary || string(eff.SSLPassword.Value()) != canary {
			t.Fatal("printing changed the value")
		}
	})
	t.Run("disk", sshCanaryDisk)
}
