package db

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db/sshtest"
)

func testKey(t *testing.T) ssh.PublicKey {
	_, s := newEd25519(t)
	return s.PublicKey()
}

// keyText is a key as a known_hosts line has it: type and base64 blob.
func keyText(k ssh.PublicKey) string {
	return k.Type() + " " + base64.StdEncoding.EncodeToString(k.Marshal())
}

// hostCert is key certified as a host key by a fresh CA.
func hostCert(t *testing.T, key ssh.PublicKey) *ssh.Certificate {
	t.Helper()
	c := &ssh.Certificate{Key: key, CertType: ssh.HostCert, ValidPrincipals: []string{"pinned.example"}, ValidBefore: ssh.CertTimeInfinity}
	_, ca := newEd25519(t)
	if err := c.SignCert(rand.Reader, ca); err != nil {
		t.Fatal(err)
	}
	return c
}

func reasonOf(err error) string {
	if se, ok := errors.AsType[*SSHError](err); ok {
		return se.Reason
	}
	return ""
}

// storeFailure is err's store refusal: reason ssh-trust-store, its line.
func storeFailure(t *testing.T, err error) *SSHError {
	t.Helper()
	se, ok := errors.AsType[*SSHError](err)
	if !ok || se.Reason != ReasonTrustStore {
		t.Fatalf("err = %v (%T), want %s", err, err, ReasonTrustStore)
	}
	return se
}

// parseUser parses data as the user's OpenSSH file at path.
func parseUser(t *testing.T, path, data string) *hostDB {
	t.Helper()
	db, err := parseHostDB(storeUser, path, []byte(data))
	if err != nil {
		t.Fatalf("parseHostDB: %v (line %d)", SSHCause(err), err.StoreLine)
	}
	return db
}

func TestEndpointEncodings(t *testing.T) {
	key := testKey(t)
	for _, c := range []struct {
		host  string
		port  int
		token string
	}{
		{"bastion.example.com", 22, "bastion.example.com"},
		{"bastion.example.com", 2222, "[bastion.example.com]:2222"},
		{"203.0.113.7", 22, "203.0.113.7"},
		{"203.0.113.7", 2222, "[203.0.113.7]:2222"},
		{"2001:db8::7", 22, "2001:db8::7"},
		{"2001:db8::7", 2222, "[2001:db8::7]:2222"},
	} {
		dial := endpointDial(c.host, c.port)
		if want := net.JoinHostPort(c.host, strconv.Itoa(c.port)); dial != want {
			t.Errorf("endpointDial(%s, %d) = %q, want %q", c.host, c.port, dial, want)
		}
		if got := endpointToken(c.host, c.port); got != c.token {
			t.Errorf("endpointToken(%s, %d) = %q, want %q", c.host, c.port, got, c.token)
		}
		line := pinLine(c.token, key)
		fields := strings.Split(strings.Fields(line)[0], "|")
		if len(fields) != 4 || fields[1] != "1" {
			t.Fatalf("pinLine = %q, want a hashed |1| line", line)
		}
		salt, _ := base64.StdEncoding.DecodeString(fields[2])
		mac := hmac.New(sha1.New, salt)
		mac.Write([]byte(c.token))
		if base64.StdEncoding.EncodeToString(mac.Sum(nil)) != fields[3] {
			t.Errorf("pinLine(%q) does not hash the token", c.token)
		}
		path := filepath.Join(t.TempDir(), "known_hosts")
		os.WriteFile(path, []byte(line+"\n"), 0o600)
		cb, err := knownhosts.New(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := cb(dial, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 22}, key); err != nil {
			t.Errorf("knownhosts.New on the pin of %s: %v", dial, err)
		}
		if err := parseUser(t, path, line).check(dial, key); err != nil {
			t.Errorf("matcher on the pin of %s: %v", dial, err)
		}
	}
}

// differential compares the matcher with knownhosts.New on corpus for
// every (dial, key) probe: outcome class, Want and Revoked.
func differential(t *testing.T, corpus string, dials []string, keys []ssh.PublicKey) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(path, []byte(corpus), 0o600); err != nil {
		t.Fatal(err)
	}
	cb, err := knownhosts.New(path)
	if err != nil {
		t.Fatal(err)
	}
	db := parseUser(t, path, corpus)
	remote := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 22}
	for _, dial := range dials {
		for i, key := range keys {
			want, got := cb(dial, remote, key), db.check(dial, key)
			if d := outcomeDiff(want, got); d != "" {
				t.Errorf("%s key %d: %s", dial, i, d)
			}
		}
	}
}

func outcomeDiff(want, got error) string {
	var wk, gk *knownhosts.KeyError
	var wr, gr *knownhosts.RevokedError
	switch {
	case want == nil || got == nil:
		if want != got {
			return "x/crypto " + errText(want) + ", matcher " + errText(got)
		}
	case errors.As(want, &wk):
		if !errors.As(got, &gk) {
			return "x/crypto " + want.Error() + ", matcher " + got.Error()
		}
		if !slices.EqualFunc(wk.Want, gk.Want, sameKnownKey) {
			return "Want " + knownList(wk.Want) + ", matcher " + knownList(gk.Want)
		}
	case errors.As(want, &wr):
		if !errors.As(got, &gr) || !sameKnownKey(wr.Revoked, gr.Revoked) {
			return "x/crypto " + want.Error() + ", matcher " + errText(got)
		}
	default:
		return "x/crypto error " + want.Error()
	}
	return ""
}

func errText(err error) string {
	if err == nil {
		return "match"
	}
	return err.Error()
}

func sameKnownKey(a, b knownhosts.KnownKey) bool {
	return a.Filename == b.Filename && a.Line == b.Line && string(a.Key.Marshal()) == string(b.Key.Marshal())
}

func knownList(ks []knownhosts.KnownKey) string {
	var s []string
	for _, k := range ks {
		s = append(s, k.String())
	}
	return "[" + strings.Join(s, ", ") + "]"
}

func TestKnownHostsMatcherDifferential(t *testing.T) {
	k1, k2, k3, k4 := testKey(t), testKey(t), testKey(t), testKey(t)
	keys := []ssh.PublicKey{k1, k2, k3, k4}
	t.Run("corpus", func(t *testing.T) {
		corpus := "# comment\n\n" +
			"bastion.example.com,203.0.113.7 " + keyText(k1) + "\n" +
			"  [bastion.example.com]:2222 " + keyText(k2) + " a comment\n" +
			"\t2001:db8::7 " + keyText(k1) + "\n" +
			"[2001:db8::7]:2222 " + keyText(k2) + "\r\n" +
			"*.example,!other.example " + keyText(k3) + "\n" +
			"db?.example,,web.example:2200 " + keyText(k4) + "\n" +
			knownhosts.HashHostname("hashed.example") + " " + keyText(k2) + "\n" +
			knownhosts.HashHostname("[hashed.example]:2222") + " " + keyText(k3) + "\n" +
			"bastion.example.com " + keyText(k3) + "\n" +
			"@revoked unrelated.example " + keyText(k4) + "\n"
		dials := []string{"bastion.example.com:22", "bastion.example.com:2222", "203.0.113.7:22", "203.0.113.7:2222",
			"[2001:db8::7]:22", "[2001:db8::7]:2222", "a.example:22", "other.example:22", "db1.example:22",
			"db12.example:22", "web.example:2200", "web.example:22", "hashed.example:22", "hashed.example:2222",
			"Bastion.example.com:22", "nowhere:22"}
		differential(t, corpus, dials, keys)
	})
	t.Run("revoked_certificate", func(t *testing.T) {
		corpus := "pinned.example " + keyText(k1) + "\n" +
			"@revoked * " + keyText(hostCert(t, k1)) + "\n" +
			"pinned.example " + keyText(k2) + "\n"
		differential(t, corpus, []string{"pinned.example:22", "elsewhere:22"}, keys)
		path := filepath.Join(t.TempDir(), "known_hosts")
		var re *knownhosts.RevokedError
		if err := parseUser(t, path, corpus).check("pinned.example:22", k1); !errors.As(err, &re) || re.Revoked.Line != 2 {
			t.Fatalf("raw key of a revoked certificate: %v, want revoked at line 2", err)
		} else if _, ok := re.Revoked.Key.(*ssh.Certificate); !ok {
			t.Errorf("Revoked.Key = %T, want the certificate entry", re.Revoked.Key)
		}
	})
	t.Run("wildcard_trailing_star", func(t *testing.T) {
		corpus := "bastion* " + keyText(k1) + "\n"
		differential(t, corpus, []string{"bastion:22", "bastion1:22", "bastion.example.com:22"}, keys)
		db := parseUser(t, "f", corpus)
		if err := db.check("bastion1:22", k1); err != nil {
			t.Errorf("bastion1: %v, want match", err)
		}
		var ke *knownhosts.KeyError
		if err := db.check("bastion:22", k1); !errors.As(err, &ke) || len(ke.Want) != 0 {
			t.Errorf("bastion: %v, want unknown", err)
		}
	})
}

func TestKnownHostsHashedEntries(t *testing.T) {
	key := testKey(t)
	hashed := func(salt []byte, token string, digest int) string {
		mac := hmac.New(sha1.New, salt)
		mac.Write([]byte(token))
		return "|1|" + base64.StdEncoding.EncodeToString(salt) + "|" + base64.StdEncoding.EncodeToString(mac.Sum(nil)[:digest])
	}
	salt := make([]byte, 20)
	rand.Read(salt)
	good := knownhosts.HashHostname("[db.example]:2222") + " " + keyText(key) + "\n"
	t.Run("match", func(t *testing.T) {
		db := parseUser(t, "f", good+hashed(salt, "db.example", 20)+" "+keyText(key)+"\n")
		for _, dial := range []string{"db.example:2222", "db.example:22"} {
			if err := db.check(dial, key); err != nil {
				t.Errorf("%s: %v", dial, err)
			}
		}
		var ke *knownhosts.KeyError
		if err := db.check("db.example:2200", key); !errors.As(err, &ke) || len(ke.Want) != 0 {
			t.Errorf("other port: %v, want unknown", err)
		}
	})
	for name, line := range map[string]string{
		"short_salt_matching_digest": hashed(salt[:19], "db.example", 20),
		"short_digest_mixed_store":   hashed(salt, "db.example", 19),
		"type_2":                     strings.Replace(hashed(salt, "db.example", 20), "|1|", "|2|", 1),
		"bad_base64":                 "|1|!!!!|" + base64.StdEncoding.EncodeToString(salt),
		"comma_list":                 hashed(salt, "db.example", 20) + ",db.example",
		"hashed_second":              "db.example," + hashed(salt, "db.example", 20),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseHostDB(storeUser, "f", []byte(good+line+" "+keyText(key)+"\n"))
			if se := storeFailure(t, err); se.StoreLine != 2 || se.Store != storeUser || se.StorePath != "f" {
				t.Errorf("store %s %s line %d, want user f line 2", se.Store, se.StorePath, se.StoreLine)
			}
		})
	}
}

func TestKnownHostsMarkerTokens(t *testing.T) {
	key := testKey(t)
	pin := "db.example " + keyText(key) + "\n"
	for name, line := range map[string]string{
		"bare_at_mixed_store": "@ db.example " + keyText(key),
		"unknown_marker":      "@foo db.example " + keyText(key),
		"second_marker":       "@revoked @cert-authority db.example " + keyText(key),
		"at_host_element":     "db.example,@other " + keyText(key),
		"at_host_first":       "@cert-authority @other " + keyText(key),
		"marker_after_host":   "db.example @revoked " + keyText(key),
		"revoked_at_host":     "@revoked db.example,@other " + keyText(key),
		"revoked_hashed_list": "@revoked " + knownhosts.HashHostname("db.example") + ",other.example " + keyText(key),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseHostDB(storeUser, "f", []byte(pin+line+"\n"))
			if se := storeFailure(t, err); se.StoreLine != 2 {
				t.Errorf("line %d, want 2", se.StoreLine)
			}
		})
	}
	t.Run("cert_authority_in_pgms_store", func(t *testing.T) {
		_, err := parseHostDB(storePGMS, "f", []byte(pin+"@cert-authority "+knownhosts.HashHostname("db.example")+" "+keyText(key)+"\n"))
		if se := storeFailure(t, err); se.StoreLine != 2 {
			t.Errorf("line %d, want 2", se.StoreLine)
		}
	})
	t.Run("leading_whitespace", func(t *testing.T) {
		db := parseUser(t, "f", pin+" \t@revoked * "+keyText(key)+"\n")
		var re *knownhosts.RevokedError
		if err := db.check("db.example:22", key); !errors.As(err, &re) || re.Revoked.Line != 2 {
			t.Errorf("check = %v, want revoked at line 2", err)
		}
	})
}

func TestKnownHostsLineTooLong(t *testing.T) {
	key := testKey(t)
	data := "db.example " + keyText(key) + "\n# " + strings.Repeat("x", 70<<10) + "\n"
	_, err := parseHostDB(storePGMS, "f", []byte(data))
	if se := storeFailure(t, err); se.StoreLine != 2 || se.StorePath != "f" {
		t.Errorf("line %d path %q, want 2 f", se.StoreLine, se.StorePath)
	}
}

func TestKnownHostsControlBytes(t *testing.T) {
	key := testKey(t)
	blob := base64.StdEncoding.EncodeToString(key.Marshal())
	pin := "ok.example " + keyText(key) + "\n"
	for name, line := range map[string]string{
		"cr_in_key_blob":    "db.example " + key.Type() + " " + blob[:10] + "\r" + blob[10:],
		"cr_in_hashed_host": strings.Replace(knownhosts.HashHostname("db.example"), "|", "|\r", 3) + " " + keyText(key),
		"nul_in_host":       "db\x00.example " + keyText(key),
		"vt_in_key_type":    "db.example " + key.Type() + "\v " + blob,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseHostDB(storeUser, "f", []byte(pin+line+"\n"))
			if se := storeFailure(t, err); se.StoreLine != 2 {
				t.Errorf("line %d, want 2", se.StoreLine)
			}
		})
	}
	t.Run("comment_not_checked", func(t *testing.T) {
		parseUser(t, "f", "db.example "+keyText(key)+" a\x01comment\n")
	})
}

func TestKnownHostsMatcherVerifiedBytesOnly(t *testing.T) {
	k1, k2 := testKey(t), testKey(t)
	path := filepath.Join(t.TempDir(), "known_hosts")
	os.WriteFile(path, []byte("db.example "+keyText(k2)+"\n"), 0o600)
	db := parseUser(t, path, "db.example "+keyText(k1)+"\n")
	if err := db.check("db.example:22", k1); err != nil {
		t.Errorf("the bytes given pin k1: %v", err)
	}
	var ke *knownhosts.KeyError
	if err := db.check("db.example:22", k2); !errors.As(err, &ke) || len(ke.Want) != 1 || ke.Want[0].Filename != path {
		t.Errorf("k2, on disk only: %v, want a mismatch naming %s", err, path)
	}
	os.Remove(path)
	if err := db.check("db.example:22", k1); err != nil {
		t.Errorf("after the file is gone: %v", err)
	}
}

func TestKnownHostsRevokedByKey(t *testing.T) {
	ts := newTestTrust(t)
	key := testKey(t)
	writeUserFile(t, ts, "@revoked unrelated.example "+keyText(key)+"\n")
	if _, err := ts.commitPin(context.Background(), "db.example", 22, key); reasonOf(err) != ReasonHostKeyRevoked {
		t.Fatalf("commitPin of a revoked key = %v, want %s", err, ReasonHostKeyRevoked)
	}
	ts2 := newTestTrust(t)
	if _, err := ts2.commitPin(context.Background(), "db.example", 22, key); err != nil {
		t.Fatal(err)
	}
	writeUserFile(t, ts2, "# revocations\n@revoked unrelated.example "+keyText(key)+"\n")
	for _, ep := range []struct {
		host string
		port int
	}{{"db.example", 22}, {"elsewhere", 2222}} {
		err := decideNow(t, ts2, ep.host, ep.port, key)
		se, ok := errors.AsType[*SSHError](err)
		var re *knownhosts.RevokedError
		if !ok || se.Reason != ReasonHostKeyRevoked || !errors.As(SSHCause(err), &re) {
			t.Fatalf("%s: %v, want revoked over the pgMS pin", ep.host, err)
		}
		if se.Store != storeUser || se.StorePath != ts2.userPath || se.StoreLine != 2 || re.Revoked.Line != 2 || re.Revoked.Filename != ts2.userPath {
			t.Errorf("revocation named %s %s:%d (%v), want the user file line 2", se.Store, se.StorePath, se.StoreLine, re.Revoked)
		}
	}
}

func TestOpenSSHInputPermissions(t *testing.T) {
	key := testKey(t)
	pin := "db.example " + keyText(key) + "\n"
	// accepted reports whether path passes as the user (or system) file:
	// any other failure (a parse error of a non-known_hosts file) is not a
	// policy refusal.
	accepted := func(t *testing.T, path string, system bool) bool {
		t.Helper()
		ts := newTestTrust(t)
		if system {
			ts.systemPath = path
		} else {
			ts.userPath = path
		}
		err := decideNow(t, ts, "db.example", 22, key)
		_, policy := errors.AsType[*config.PolicyError](SSHCause(err))
		if policy {
			storeFailure(t, err)
		}
		return !policy
	}
	tmpFile := func(t *testing.T, mode os.FileMode) string {
		path := filepath.Join(t.TempDir(), "known_hosts")
		os.WriteFile(path, []byte(pin), 0o600)
		os.Chmod(path, mode)
		return path
	}
	t.Run("missing_is_empty", func(t *testing.T) {
		ts := newTestTrust(t)
		if err := decideNow(t, ts, "db.example", 22, key); reasonOf(err) != ReasonHostUnknown {
			t.Errorf("no OpenSSH files: %v, want unknown", err)
		}
	})
	t.Run("user_owner_user", func(t *testing.T) {
		ts := newTestTrust(t)
		writeUserFile(t, ts, pin)
		if err := decideNow(t, ts, "db.example", 22, key); err != nil {
			t.Errorf("the user's own file: %v, want match", err)
		}
	})
	t.Run("system_owner_user", func(t *testing.T) {
		if accepted(t, tmpFile(t, 0o644), true) {
			t.Error("a system file owned by the user was accepted")
		}
	})
	if runtime.GOOS == "windows" {
		windir := os.Getenv("SystemRoot")
		admins := filepath.Join(os.Getenv("ProgramData"), "Microsoft", "Windows", "Start Menu", "desktop.ini")
		for _, c := range []struct {
			name, path string
			system     bool
		}{
			{"user_owner_administrators", admins, false},
			{"user_owner_system", filepath.Join(windir, "win.ini"), false},
			{"system_owner_administrators", admins, true},
		} {
			t.Run(c.name, func(t *testing.T) {
				if !accepted(t, c.path, c.system) {
					t.Errorf("%s refused", c.path)
				}
			})
		}
		t.Run("system_owner_system", func(t *testing.T) {
			if accepted(t, filepath.Join(windir, "win.ini"), true) {
				t.Error("a system file owned by SYSTEM was accepted")
			}
		})
		t.Run("user_other_owner", func(t *testing.T) {
			if accepted(t, filepath.Join(windir, "notepad.exe"), false) {
				t.Error("a file owned by TrustedInstaller was accepted")
			}
		})
		for _, system := range []bool{false, true} {
			t.Run("write_grant_system_"+strconv.FormatBool(system), func(t *testing.T) {
				path := tmpFile(t, 0o600)
				if out, err := exec.Command("icacls", path, "/grant", "*S-1-1-0:(W)").CombinedOutput(); err != nil {
					t.Fatalf("icacls: %v: %s", err, out)
				}
				if accepted(t, path, system) {
					t.Error("a file Everyone may write was accepted")
				}
			})
		}
		t.Run("read_grant_accepted", func(t *testing.T) {
			path := tmpFile(t, 0o600)
			if out, err := exec.Command("icacls", path, "/grant", "*S-1-1-0:(R)").CombinedOutput(); err != nil {
				t.Fatalf("icacls: %v: %s", err, out)
			}
			if !accepted(t, path, false) {
				t.Error("a file Everyone may only read was refused")
			}
		})
		return
	}
	t.Run("system_owner_root", func(t *testing.T) {
		fi, err := os.Stat("/etc/hosts")
		if err != nil || fi.Mode().Perm()&0o022 != 0 {
			t.Skip("no root-owned, read-only /etc/hosts")
		}
		if !accepted(t, "/etc/hosts", true) {
			t.Error("/etc/hosts refused as the system file")
		}
	})
	t.Run("user_other_owner", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root owns /etc/hosts")
		}
		if accepted(t, "/etc/hosts", false) {
			t.Error("a root-owned user file was accepted")
		}
	})
	for _, mode := range []os.FileMode{0o620, 0o602} {
		t.Run("write_grant_"+strconv.FormatUint(uint64(mode), 8), func(t *testing.T) {
			if accepted(t, tmpFile(t, mode), false) {
				t.Errorf("a user file with mode %o was accepted", mode)
			}
		})
	}
	t.Run("read_grant_accepted", func(t *testing.T) {
		if !accepted(t, tmpFile(t, 0o644), false) {
			t.Error("a user file with mode 644 was refused")
		}
	})
}

func TestOpenSSHFilesUntouched(t *testing.T) {
	ts := newTestTrust(t)
	k1, k2 := testKey(t), testKey(t)
	writeUserFile(t, ts, "a.example "+keyText(k1)+"\n")
	before, _ := os.ReadFile(ts.userPath)
	fi, _ := os.Stat(ts.userPath)
	names := dirNames(t, filepath.Dir(ts.userPath))
	if err := decideNow(t, ts, "a.example", 22, k1); err != nil {
		t.Fatal(err)
	}
	if _, err := ts.commitPin(context.Background(), "b.example", 22, k2); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(ts.userPath)
	fi2, _ := os.Stat(ts.userPath)
	if string(after) != string(before) || !fi2.ModTime().Equal(fi.ModTime()) {
		t.Error("the user's known_hosts changed")
	}
	if got := dirNames(t, filepath.Dir(ts.userPath)); !slices.Equal(got, names) {
		t.Errorf("~/.ssh holds %v, was %v", got, names)
	}
	if _, err := os.Stat(ts.systemPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("system file created: %v", err)
	}
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestHashedPinRemoval(t *testing.T) {
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("no ssh-keygen installed")
	}
	ts := newTestTrust(t)
	key := testKey(t)
	eps := []struct {
		host  string
		port  int
		token string
	}{
		{"bastion.example.com", 22, "bastion.example.com"},
		{"bastion.example.com", 2222, "[bastion.example.com]:2222"},
		{"203.0.113.7", 22, "203.0.113.7"},
		{"203.0.113.7", 2222, "[203.0.113.7]:2222"},
		{"2001:db8::7", 22, "2001:db8::7"},
		{"2001:db8::7", 2222, "[2001:db8::7]:2222"},
	}
	for _, ep := range eps {
		if _, err := ts.commitPin(context.Background(), ep.host, ep.port, key); err != nil {
			t.Fatalf("commitPin(%s): %v", ep.token, err)
		}
	}
	store := filepath.Join(ts.dir, trustStoreName)
	for i, ep := range eps {
		if out, err := exec.Command(keygen, "-R", ep.token, "-f", store).CombinedOutput(); err != nil {
			t.Fatalf("ssh-keygen -R %s: %v: %s", ep.token, err, out)
		}
		for j, other := range eps {
			err := decideNow(t, ts, other.host, other.port, key)
			if j <= i && reasonOf(err) != ReasonHostUnknown || j > i && err != nil {
				t.Errorf("after removing %s: %s = %v", ep.token, other.token, err)
			}
		}
	}
	if b, err := os.ReadFile(store); err != nil || strings.TrimSpace(string(b)) != "" {
		t.Errorf("store after removing every pin: %q, %v; want empty", b, err)
	}
}

func TestHostKeyOutcomes(t *testing.T) {
	_, hostKey := newEd25519(t)
	_, other := newEd25519(t)
	_, client := newEd25519(t)
	pg := &sshtest.PGStub{}
	pgAddr, err := pg.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pg.Close)
	for _, c := range []struct {
		name, reason string
		user         func(token string) string
		prompt       bool // the TUI: an unknown host raises the TOFU prompt, declined
	}{
		{name: "match", user: func(tok string) string { return tok + " " + keyText(hostKey.PublicKey()) }},
		{name: "mismatch", reason: ReasonHostKeyMismatch, user: func(tok string) string { return tok + " " + keyText(other.PublicKey()) }},
		{name: "revoked", reason: ReasonHostKeyRevoked, user: func(tok string) string {
			return tok + " " + keyText(hostKey.PublicKey()) + "\n@revoked * " + keyText(hostKey.PublicKey())
		}},
		{name: "tofu_declined", reason: ReasonHostUnknown, prompt: true},
		{name: "unknown_noninteractive", reason: ReasonHostUnknown},
		{name: "store_error", reason: ReasonTrustStore, user: func(tok string) string { return "@foo " + tok + " " + keyText(hostKey.PublicKey()) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := &sshtest.Server{HostKeys: []ssh.Signer{hostKey}, User: "u", Password: "pw",
				AuthorizedKeys: []ssh.PublicKey{client.PublicKey()}, Targets: map[string]string{"db:5432": pgAddr},
				KeyboardInteractive: func(ask ssh.KeyboardInteractiveChallenge) error {
					_, err := ask("", "", []string{"code"}, []bool{false})
					return err
				}}
			addr, err := srv.Start()
			if err != nil {
				t.Fatal(err)
			}
			defer srv.Close()
			_, ps, _ := net.SplitHostPort(addr)
			port, _ := strconv.Atoi(ps)
			ts := newTestTrust(t)
			if c.user != nil {
				writeUserFile(t, ts, c.user(endpointToken("127.0.0.1", port))+"\n")
			}
			var sigs sshtest.Signatures
			var passwords, kis int
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg := &ssh.ClientConfig{User: "u", Timeout: 5 * time.Second,
				HostKeyCallback: ts.tracedHostKeyCallback(ctx, "127.0.0.1", port, nil, nil),
				Auth: []ssh.AuthMethod{
					ssh.PublicKeys(sigs.Signer(client)),
					ssh.PasswordCallback(func() (string, error) { passwords++; return "pw", nil }),
					ssh.KeyboardInteractive(func(string, string, []string, []bool) ([]string, error) { kis++; return []string{"x"}, nil }),
				}}
			conn, err := net.Dial("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			sc, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
			if c.reason == "" {
				if err != nil {
					t.Fatalf("handshake: %v", err)
				}
				cl := ssh.NewClient(sc, chans, reqs)
				pc, err := cl.Dial("tcp", "db:5432")
				if err != nil {
					t.Fatalf("direct-tcpip: %v", err)
				}
				pc.Close()
				cl.Close()
				if got := srv.Counts(); !got.AuthRequested || got.Opens != 1 {
					t.Errorf("match: counts %+v, want auth and one open", got)
				}
				return
			}
			conn.Close()
			if got := reasonOf(err); got != c.reason {
				t.Fatalf("handshake error %v: reason %q, want %q", err, got, c.reason)
			}
			if c.prompt {
				// Declined: no commit, no second handshake.
				if _, err := os.Stat(filepath.Join(ts.dir, trustStoreName)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("declined TOFU left a store: %v", err)
				}
			}
			srv.Close()
			got := srv.Counts()
			if got.AuthRequested || sigs.Count() != 0 || passwords != 0 || kis != 0 || got.Opens != 0 || got.PGDials != 0 || got.Passwords != 0 || got.KIExchanges != 0 {
				t.Errorf("refused host key reached the wire: %+v, signatures %d, password %d, ki %d", got, sigs.Count(), passwords, kis)
			}
		})
	}
}
