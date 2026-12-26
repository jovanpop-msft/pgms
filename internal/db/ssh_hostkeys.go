package db

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// The stores a host-key decision combines.
const (
	storePGMS   = "pgms"
	storeUser   = "user"
	storeSystem = "system"
)

// endpointDial is host:port as dialled; endpointToken its known_hosts form.
func endpointDial(host string, port int) string { return net.JoinHostPort(host, strconv.Itoa(port)) }

func endpointToken(host string, port int) string {
	return knownhosts.Normalize(endpointDial(host, port))
}

// pinLine is the hashed known_hosts line pinning key for token.
func pinLine(token string, key ssh.PublicKey) string {
	return knownhosts.HashHostname(token) + " " + key.Type() + " " + base64.StdEncoding.EncodeToString(key.Marshal())
}

type hostPattern struct {
	negate     bool
	host, port string
}

// hostLine is a pin or @cert-authority line: hashed (salt set) or patterns.
type hostLine struct {
	salt, hash []byte
	pats       []hostPattern
	known      knownhosts.KnownKey
}

// match reports whether the line names the endpoint host:port (token its
// normalized form), as x/crypto's matchers.
func (l *hostLine) match(host, port, token string) bool {
	if l.salt != nil {
		m := hmac.New(sha1.New, l.salt)
		m.Write([]byte(token))
		return hmac.Equal(m.Sum(nil), l.hash)
	}
	matched := false
	for _, p := range l.pats {
		if !wildcardMatch(p.host, host) || p.port != port {
			continue
		}
		if p.negate {
			return false
		}
		matched = true
	}
	return matched
}

// wildcardMatch is x/crypto's: * and ? byte-wise, * never matching an empty
// remainder.
func wildcardMatch(pat, s string) bool {
	for {
		if pat == "" {
			return s == ""
		}
		if s == "" {
			return false
		}
		if pat[0] == '*' {
			if len(pat) == 1 {
				return true
			}
			for j := range len(s) {
				if wildcardMatch(pat[1:], s[j:]) {
					return true
				}
			}
			return false
		}
		if pat[0] != '?' && pat[0] != s[0] {
			return false
		}
		pat, s = pat[1:], s[1:]
	}
}

// hostDB is one known_hosts store parsed strictly from the bytes read.
type hostDB struct {
	store, path string
	revoked     map[string]knownhosts.KnownKey // by plain key blob
	pins, cas   []hostLine
}

// parseHostDB parses store's bytes: any bad line fails the whole store.
func parseHostDB(store, path string, data []byte) (*hostDB, *SSHError) {
	db := &hostDB{store: store, path: path, revoked: map[string]knownhosts.KnownKey{}}
	sc := bufio.NewScanner(bytes.NewReader(data))
	n := 0
	for sc.Scan() {
		n++
		if err := db.parseLine(sc.Bytes(), n); err != nil {
			return nil, db.storeError(n, err)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, db.storeError(n+1, err)
	}
	return db, nil
}

// storeError is a refusal naming the store's line (0: the whole file).
func (db *hostDB) storeError(line int, err error) *SSHError {
	return storeRefusal(ReasonTrustStore, db.store, db.path, line, err)
}

func storeRefusal(reason, store, path string, line int, err error) *SSHError {
	e := newSSHError(reason, SSHPhaseHostKey, err)
	e.Store, e.StorePath, e.StoreLine = store, path, line
	return e
}

func (db *hostDB) parseLine(raw []byte, n int) error {
	line := bytes.Trim(raw, " \t")
	if len(line) == 0 || line[0] == '#' {
		return nil
	}
	f := strings.FieldsFunc(string(line), func(r rune) bool { return r == ' ' || r == '\t' })
	marker := ""
	if strings.HasPrefix(f[0], "@") {
		if f[0] != "@revoked" && f[0] != "@cert-authority" {
			return fmt.Errorf("unknown marker %q", f[0])
		}
		marker, f = f[0][1:], f[1:]
	}
	if len(f) < 3 {
		return errors.New("missing host, key type or key")
	}
	for _, tok := range f[:3] {
		if strings.ContainsFunc(tok, func(r rune) bool { return r < 0x20 }) {
			return errors.New("control byte in an entry")
		}
	}
	m, hosts, key, _, rest, err := ssh.ParseKnownHosts(line)
	if err != nil {
		return err
	}
	if m != marker || len(bytes.TrimSpace(rest)) != 0 {
		return errors.New("malformed entry")
	}
	known := knownhosts.KnownKey{Key: key, Filename: db.path, Line: n}
	if marker == "cert-authority" && db.store == storePGMS {
		return errors.New("@cert-authority in the pgMS store")
	}
	l, err := db.parseHosts(hosts)
	if err != nil {
		return err
	}
	if marker == "revoked" {
		db.revoked[plainKeyBlob(key)] = known
		return nil
	}
	l.known = known
	if marker == "" {
		db.pins = append(db.pins, l)
	} else {
		db.cas = append(db.cas, l)
	}
	return nil
}

func (db *hostDB) parseHosts(hosts []string) (hostLine, error) {
	var l hostLine
	for _, h := range hosts {
		if strings.HasPrefix(h, "@") {
			return l, fmt.Errorf("unexpected marker %q", h)
		}
		if strings.HasPrefix(h, "|") {
			if len(hosts) != 1 {
				return l, errors.New("a hashed host must be the only one")
			}
			return parseHashed(h)
		}
	}
	for _, h := range hosts {
		if h == "" {
			continue
		}
		var p hostPattern
		if db.store == storePGMS && (strings.ContainsAny(h, "*?") || h[0] == '!') {
			return l, fmt.Errorf("pattern %q in the pgMS store", h)
		}
		if h[0] == '!' {
			p.negate, h = true, h[1:]
		}
		if h == "" {
			return l, errors.New("negation without a host")
		}
		var err error
		if p.host, p.port, err = net.SplitHostPort(h); err != nil {
			if h[0] == '[' {
				return l, err
			}
			p.host, p.port = h, "22"
		}
		l.pats = append(l.pats, p)
	}
	return l, nil
}

// parseHashed parses |1|salt|hash, both 20 bytes.
func parseHashed(h string) (hostLine, error) {
	c := strings.Split(h, "|")
	if len(c) != 4 || c[1] != "1" {
		return hostLine{}, errors.New("unsupported hashed host")
	}
	salt, err := base64.StdEncoding.DecodeString(c[2])
	if err != nil {
		return hostLine{}, err
	}
	hash, err := base64.StdEncoding.DecodeString(c[3])
	if err != nil {
		return hostLine{}, err
	}
	if len(salt) != sha1.Size || len(hash) != sha1.Size {
		return hostLine{}, errors.New("hashed host salt or digest is not 20 bytes")
	}
	return hostLine{salt: salt, hash: hash}, nil
}

// plainKeyBlob is key's material: a certificate's certified key.
func plainKeyBlob(key ssh.PublicKey) string {
	if c, ok := key.(*ssh.Certificate); ok {
		return string(c.Key.Marshal())
	}
	return string(key.Marshal())
}

// check is x/crypto's check: revoked, then the pins naming dial in file
// order — nil on the first equal key, else a *knownhosts.KeyError whose
// Want is empty when no pin names dial.
func (db *hostDB) check(dial string, key ssh.PublicKey) error {
	if r, ok := db.revoked[plainKeyBlob(key)]; ok {
		return &knownhosts.RevokedError{Revoked: r}
	}
	host, port, err := net.SplitHostPort(dial)
	if err != nil {
		return err
	}
	token := knownhosts.Normalize(dial)
	ke := &knownhosts.KeyError{}
	for _, l := range db.pins {
		if l.match(host, port, token) {
			ke.Want = append(ke.Want, l.known)
			if bytes.Equal(l.known.Key.Marshal(), key.Marshal()) {
				return nil
			}
		}
	}
	return ke
}

// caAsRaw is the @cert-authority line naming dial whose key is key.
func (db *hostDB) caAsRaw(dial string, key ssh.PublicKey) (knownhosts.KnownKey, bool) {
	host, port, _ := net.SplitHostPort(dial)
	for _, l := range db.cas {
		if l.match(host, port, knownhosts.Normalize(dial)) && bytes.Equal(l.known.Key.Marshal(), key.Marshal()) {
			return l.known, true
		}
	}
	return knownhosts.KnownKey{}, false
}

// result is db's own verdict on key at dial and the line deciding it.
func (db *hostDB) result(dial string, key ssh.PublicKey) (int, string) {
	if r, ok := db.revoked[plainKeyBlob(key)]; ok {
		return r.Line, "revoked"
	}
	if ca, ok := db.caAsRaw(dial, key); ok {
		return ca.Line, "mismatch"
	}
	host, port, _ := net.SplitHostPort(dial)
	token := knownhosts.Normalize(dial)
	line, result := 0, "unknown"
	for _, l := range db.pins {
		if !l.match(host, port, token) {
			continue
		}
		if bytes.Equal(l.known.Key.Marshal(), key.Marshal()) {
			return l.known.Line, "match"
		}
		if line == 0 {
			line, result = l.known.Line, "mismatch"
		}
	}
	return line, result
}

// hostKeyFields are the hostkey line's fields (contracts/ssh-trace.md):
// key's type and fingerprint, each store's result and the decision err is.
func hostKeyFields(stores []storeRead, dial string, key ssh.PublicKey, err error) []SSHField {
	fields := []SSHField{{"type", key.Type()}, {"fp", ssh.FingerprintSHA256(key)}}
	home, _ := os.UserHomeDir()
	for _, s := range stores {
		var store, path, result string
		var line int
		if s.err != nil {
			store, path, line, result = s.err.Store, s.err.StorePath, s.err.StoreLine, "error"
		} else {
			store, path = s.db.store, s.db.path
			line, result = s.db.result(dial, key)
		}
		fields = append(fields, SSHField{"store." + store, tildePath(path, home) + ":" + strconv.Itoa(line) + ":" + result})
	}
	decision := "accept"
	if se, ok := errors.AsType[*SSHError](err); ok && se.Reason == ReasonHostUnknown {
		decision = "prompt"
	} else if err != nil {
		decision = "refuse"
	}
	return append(fields, SSHField{"decision", decision})
}

// storeRead is one store as an evaluation read it: parsed, or its error.
type storeRead struct {
	db  *hostDB
	err *SSHError
}

// decideHostKey combines the stores: revoked anywhere, else any store
// error, else a mismatch anywhere, else a match, else unknown.
func decideHostKey(stores []storeRead, dial string, key ssh.PublicKey) error {
	refuse := func(reason string, db *hostDB, line int, err error) error {
		e := storeRefusal(reason, db.store, db.path, line, err)
		e.token = knownhosts.Normalize(dial)
		return e
	}
	for _, s := range stores {
		if s.db != nil {
			if r, ok := s.db.revoked[plainKeyBlob(key)]; ok {
				return refuse(ReasonHostKeyRevoked, s.db, r.Line, &knownhosts.RevokedError{Revoked: r})
			}
		}
	}
	for _, s := range stores {
		if s.err != nil {
			return s.err
		}
	}
	if _, ok := key.(*ssh.Certificate); ok {
		return newSSHError(ReasonUnsupported, SSHPhaseHostKey, errors.New("host certificates are not supported"))
	}
	matched := false
	for _, s := range stores {
		if ca, ok := s.db.caAsRaw(dial, key); ok {
			return refuse(ReasonHostKeyMismatch, s.db, ca.Line, errors.New("a certificate authority key used as a host key"))
		}
		err := s.db.check(dial, key)
		var ke *knownhosts.KeyError
		if err == nil {
			matched = true
		} else if !errors.As(err, &ke) {
			return s.db.storeError(0, err)
		} else if len(ke.Want) > 0 {
			return refuse(ReasonHostKeyMismatch, s.db, ke.Want[0].Line, ke)
		}
	}
	if matched {
		return nil
	}
	e := newSSHError(ReasonHostUnknown, SSHPhaseHostKey, &knownhosts.KeyError{})
	e.token, e.hostKey = knownhosts.Normalize(dial), key
	return e
}

// pinnedHostKeyAlgorithms is dial's host-key algorithm preference: those
// of the keys pinned for it first, then the rest x/crypto supports; nil,
// x/crypto's default, when no key is pinned (specs/001-ssh-tunnel-login/research.md D6).
func pinnedHostKeyAlgorithms(stores []storeRead, dial string) []string {
	host, port, err := net.SplitHostPort(dial)
	if err != nil {
		return nil
	}
	var out []string
	add := func(algs ...string) {
		for _, a := range algs {
			if !slices.Contains(out, a) {
				out = append(out, a)
			}
		}
	}
	for _, s := range stores {
		if s.db == nil {
			continue
		}
		for _, l := range s.db.pins {
			if !l.match(host, port, knownhosts.Normalize(dial)) {
				continue
			}
			if t := l.known.Key.Type(); t == ssh.KeyAlgoRSA {
				add(ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA)
			} else {
				add(t)
			}
		}
	}
	if out == nil {
		return nil
	}
	add(ssh.SupportedAlgorithms().HostKeys...)
	return out
}
