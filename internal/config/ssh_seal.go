package config

// v2: seals of an SSH profile (data-model §3): AES-256-GCM under pgms.key,
// the same key as v1:, with an AAD of a purpose label, the record id and the
// canonical route, each length-prefixed so no two tuples share an AAD.
// route_auth seals a fixed marker: it opening proves the route is one pgMS
// saved. A record is authorized only once every present seal opens.

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io/fs"
	"strings"

	"github.com/radix29/gokit/secret"
)

// SSHState is an SSH record's load state.
type SSHState string

const (
	SSHStateValid         SSHState = "valid"
	SSHStateInvalid       SSHState = "ssh-settings-invalid"
	SSHStateNotAuthorized SSHState = "route-not-authorized"
	SSHStateNoSecretSaved SSHState = "no-secret-saved"
)

const (
	purposeRoute = "pgms-route-v1"
	routeMarker  = "pgms-route"
	sealPrefix   = "v2:"
)

var secretPurposes = map[SecretKind]string{
	SecretDBPassword:    "pgms-db-password-v1",
	SecretSSHPassword:   "pgms-ssh-password-v1",
	SecretSSHPassphrase: "pgms-ssh-passphrase-v1",
}

// routeAAD is LP(purpose) LP(id) LP(each route field), LP(s) being s's
// length as a big-endian uint32, then s.
func routeAAD(purpose, id string, r Route) []byte {
	var b []byte
	for _, s := range []string{purpose, id, r.SSHToken, r.SSHUser, r.SSHAuth, r.KeyFile,
		r.DBHost, r.DBPort, r.DBUser, r.SSLMode, r.SSLRootCert, r.ExtraProperties} {
		b = binary.BigEndian.AppendUint32(b, uint32(len(s)))
		b = append(b, s...)
	}
	return b
}

func seal(key []byte, purpose, id string, r Route, plaintext string) (string, error) {
	s, err := secret.Seal(key, plaintext, routeAAD(purpose, id, r))
	if err != nil || s == "" {
		return s, err
	}
	return sealPrefix + s, nil
}

// openSSHSeal opens an SSH profile's seals: a seam so tests can count the
// opens.
var openSSHSeal = secret.Open

// open is a v2: seal's plaintext; false for anything else or a failed open.
func open(key []byte, purpose, id string, r Route, sealed string) (string, bool) {
	s, ok := strings.CutPrefix(sealed, sealPrefix)
	if !ok {
		return "", false
	}
	// A bare "v2:" opens as an empty secret: never a saved one.
	v, ok := openSSHSeal(key, s, routeAAD(purpose, id, r))
	return v, ok && v != ""
}

// SealRoute is record id's route_auth for r.
func SealRoute(key []byte, id string, r Route) (string, error) {
	return seal(key, purposeRoute, id, r, routeMarker)
}

func openRoute(key []byte, id string, r Route, sealed string) bool {
	m, ok := open(key, purposeRoute, id, r, sealed)
	return ok && m == routeMarker
}

// SealSecret seals value as kind for record id on r; "" for an empty value.
func SealSecret(key []byte, kind SecretKind, id string, r Route, value []byte) (string, error) {
	return seal(key, secretPurposes[kind], id, r, string(value))
}

// SSHSeals are an SSH record's sealed fields as stored.
type SSHSeals struct {
	RouteAuth, Password, SSHSecret string
}

// AuthorizeRoute is c's state given its seals: invalid when the validator
// refuses it or an agent record carries a secret, not authorized for any v1:
// value or a route_auth that does not open for c's route.
func AuthorizeRoute(key []byte, c *Connection, s SSHSeals) SSHState {
	if ValidateSSH(c) != nil || c.SSH.Auth == SSHAuthAgent && s.SSHSecret != "" {
		return SSHStateInvalid
	}
	for _, v := range []string{s.RouteAuth, s.Password, s.SSHSecret} {
		if strings.HasPrefix(v, "v1:") {
			return SSHStateNotAuthorized
		}
	}
	if !openRoute(key, c.RecordID, RouteOf(c), s.RouteAuth) {
		return SSHStateNotAuthorized
	}
	return SSHStateValid
}

// OpenCredentials authorizes c and opens its saved secrets, all of them
// before any is used: one failing drops the others and the record is not
// authorized. A password-auth record with no saved SSH password is
// no-secret-saved; its DB password, if any, is still returned.
func OpenCredentials(key []byte, c *Connection, s SSHSeals) (db, ssh *SecretHolder, st SSHState) {
	if st = AuthorizeRoute(key, c, s); st != SSHStateValid {
		return nil, nil, st
	}
	kind := SecretSSHPassword
	if c.SSH.Auth == SSHAuthKey {
		kind = SecretSSHPassphrase
	}
	db, dbOK := openSecret(key, SecretDBPassword, c, s.Password)
	ssh, sshOK := openSecret(key, kind, c, s.SSHSecret)
	if !dbOK || !sshOK {
		for _, h := range []*SecretHolder{db, ssh} {
			if h != nil {
				h.Drop()
			}
		}
		return nil, nil, SSHStateNotAuthorized
	}
	if ssh == nil && c.SSH.Auth == SSHAuthPassword {
		return db, nil, SSHStateNoSecretSaved
	}
	return db, ssh, SSHStateValid
}

// openSecret is a remembered secret, nil (and true) when none is saved.
func openSecret(key []byte, kind SecretKind, c *Connection, sealed string) (*SecretHolder, bool) {
	if sealed == "" {
		return nil, true
	}
	v, ok := open(key, secretPurposes[kind], c.RecordID, RouteOf(c), sealed)
	if !ok {
		return nil, false
	}
	return NewSecret(kind, []byte(v), true), true
}

// KeyMissingError is pgms.key absent while seals made with it exist: the
// SSH path never creates a new key then, which would orphan them.
type KeyMissingError struct{ Path string }

func (e *KeyMissingError) Error() string {
	return e.Path + " is missing but saved passwords need it; restore it, or clear the saved passwords"
}

// CreateKeyIfAbsent is pgms.key, created by the first SSH save: 32 random
// bytes in a private temp, synced, then published without replacing (a hard
// link on Unix, a write-through rename on Windows), so a racing creator,
// pgMS's or gokit's, keeps one key and the loser adopts it. sealsExist
// refuses creation with *KeyMissingError.
func (p *PrivateDir) CreateKeyIfAbsent(sealsExist bool) ([]byte, error) {
	key, err := p.ReadKey()
	if !errors.Is(err, fs.ErrNotExist) {
		return key, err
	}
	if sealsExist {
		return nil, &KeyMissingError{p.name(keyFileName)}
	}
	tmp, f, tf, err := p.createTemp(keyFileName)
	if err != nil {
		return nil, err
	}
	key = make([]byte, secret.KeySize)
	rand.Read(key)
	_, err = f.Write(key)
	if err == nil {
		err = f.Sync()
	}
	f.Close()
	if err == nil {
		err = fsStep("link", keyFileName)
	}
	if err == nil {
		err = p.sameName(tmp, tf.id)
	}
	if err == nil {
		if err = p.d.linkNoReplace(tmp, keyFileName); err == nil {
			// Defence in depth: no step seam lies between link and check.
			err = p.sameName(keyFileName, tf.id)
		}
		if err == nil {
			err = p.d.sync() // the key's name durable before the temp goes
		}
	}
	lost := errors.Is(err, fs.ErrExist) // lost the race: adopt the winner's key
	p.d.remove(tmp, sameFile(tf.id))    // Unix: the link's second name; Windows: already renamed
	if err != nil && !lost {
		return nil, err
	}
	if err := p.d.sync(); err != nil {
		return nil, err
	}
	return p.ReadKey()
}
