package config

// SSH profiles live in ssh_connections.json beside config.json
// (contracts/ssh-profile-file.md): read and written only through the
// private-file policy (fspolicy.go) under the file's own OS lock, changed by
// ops replayed by record id (data-model §12), never written by a pre-feature
// binary nor written into config.json.

import (
	"bytes"
	crand "crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/radix29/gokit/fileutil"
	"github.com/radix29/pgmo"
)

const (
	sshFileName    = "ssh_connections.json"
	sshLockName    = sshFileName + ".lock"
	sshFileVersion = 1
)

// Alias-commit timings (gokit fileutil/lock.go's for the legacy lock).
// Variables so tests can shorten the deadline.
var (
	aliasLockDeadline = 5 * time.Second
	legacyLockStale   = 10 * time.Second
	legacyLockMaxAge  = legacyLockStale - 2*time.Second
	legacyWaitStale   = 4 * time.Second
)

// sshNow, legacyNow (the legacy lock's clock) and newRecordID are seams for
// tests.
var (
	sshNow      = time.Now
	legacyNow   = time.Now
	newRecordID = func() string {
		var b [16]byte
		crand.Read(b[:])
		b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
		return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
	}
)

// ErrSettingsBusy is a save that could not take its locks within the 5 s
// deadline; its changes stay pending.
var ErrSettingsBusy = errors.New("settings busy: another pgMS process is saving; try again")

// ErrProfileAmbiguous is a name that matches profiles in both files, or one
// alias held twice: refused, never resolved.
var ErrProfileAmbiguous = errors.New("the name matches more than one saved profile")

// ErrSSHRowChanged is a delete of an invalid SSH row refused because the
// rows identical to it changed in number since it was listed: which one it
// was cannot be proven.
var ErrSSHRowChanged = errors.New("the invalid SSH profile changed since it was listed; nothing deleted")

// ErrProfileChanged is a Reauthorize whose record changed or went since the
// confirmation: nothing was written.
var ErrProfileChanged = errors.New("config: the profile changed since the confirmation; nothing saved")

// errRetry is an alias-commit attempt that must release its locks and retry.
var errRetry = errors.New("retry")

// AliasTakenError is an alias already used, ignoring case, in either file, as
// an alias or a name another lookup would match; By names the holder when
// known.
type AliasTakenError struct{ Alias, By string }

func (e *AliasTakenError) Error() string {
	by := e.By
	if by == "" {
		by = "another saved connection"
	}
	return fmt.Sprintf("the profile name %q is already used by %s", e.Alias, by)
}

// SSHFileVersionError is an ssh_connections.json of another version: no SSH
// profile loads from it and nothing is written to either file.
type SSHFileVersionError struct {
	Path    string
	Version int
}

func (e *SSHFileVersionError) Error() string {
	return fmt.Sprintf("%s has version %d, which this pgMS cannot read; SSH profiles are unavailable", e.Path, e.Version)
}

type sshFile struct {
	Version     int         `json:"version"`
	Connections []sshRecord `json:"connections"`
}

// sshRecord is one SSH profile as stored. A record with a wrongly typed
// member keeps its bytes (raw), is ssh-settings-invalid and is written back
// unchanged.
type sshRecord struct {
	ID                string       `json:"id"`
	Name              string       `json:"name"`
	Profile           string       `json:"profile"`
	Host              string       `json:"host"`
	Port              int          `json:"port"`
	Database          string       `json:"database"`
	User              string       `json:"user"`
	SSLMode           pgmo.SSLMode `json:"sslmode"`
	SSLRootCert       string       `json:"sslrootcert"`
	ExtraProperties   string       `json:"extra_properties"`
	MaxAllow          AllowClass   `json:"max_allow"`
	LastUsed          string       `json:"last_used"`
	RememberPassword  bool         `json:"remember_password"`
	RememberSSHSecret bool         `json:"remember_ssh_secret"`
	Password          string       `json:"password"`
	PasswordRev       int          `json:"password_rev"`
	SSHSecretRev      int          `json:"ssh_secret_rev"`
	SSH               *SSHSettings `json:"ssh"`
	SSHSecret         string       `json:"ssh_secret"`
	RouteAuth         string       `json:"route_auth"`

	raw   json.RawMessage
	state SSHState
}

func (r *sshRecord) UnmarshalJSON(data []byte) error {
	type fields sshRecord // without this method
	var w fields
	err := json.Unmarshal(data, &w)
	if err != nil && !isTypeError(err) {
		return err
	}
	*r = sshRecord(w)
	if err != nil {
		r.raw = slices.Clone(data)
	}
	return nil
}

func (r sshRecord) MarshalJSON() ([]byte, error) {
	if r.raw != nil {
		return r.raw, nil
	}
	type fields sshRecord
	return json.Marshal(fields(r))
}

// conn is r as a Connection: SSH never nil, Name the record's name or else
// the generated one.
func (r *sshRecord) conn() Connection {
	var s SSHSettings
	if r.SSH != nil {
		s = *r.SSH
	}
	c := Connection{
		Name: r.Name, Host: r.Host, Port: r.Port, Database: r.Database, User: r.User,
		SSLMode: r.SSLMode, SSLRootCert: r.SSLRootCert, ExtraProperties: r.ExtraProperties,
		SSH: &s, RecordID: r.ID, SSHState: r.state,
		RememberPassword: r.RememberPassword, Profile: r.Profile, MaxAllow: r.MaxAllow,
	}
	if c.Name == "" {
		c.Name = c.GeneratedName()
	}
	return c
}

// rowHandle addresses a record its id cannot (an invalid one): its digest
// (rowOf), and the number n of identical rows; they are interchangeable,
// so deleting the first is deleting any.
type rowHandle struct {
	hash string
	n    int
}

// rowOf digests r as the writer serialises it (json.Marshal: compacted,
// HTML-escaped), so a row rewritten by another save still matches.
func rowOf(r sshRecord) string {
	b, _ := json.Marshal(r)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (r *sshRecord) lastUsed() time.Time {
	t, _ := time.Parse(time.RFC3339, r.LastUsed)
	return t
}

func (r *sshRecord) sealed() bool {
	return r.raw != nil || r.RouteAuth != "" || r.Password != "" || r.SSHSecret != ""
}

// markStates sets each record's load state without opening a seal:
// invalid, not authorized (a v1: value, no route_auth, or no usable key),
// else "" (authorized only once route_auth opens, AuthorizeRoute).
func markStates(recs []sshRecord, keyOK bool) {
	ids := map[string]int{}
	for _, r := range recs {
		ids[r.ID]++
	}
	for i := range recs {
		r := &recs[i]
		c := r.conn()
		switch {
		case r.raw != nil, r.ID == "", ids[r.ID] > 1, r.SSH == nil, r.PasswordRev < 0, r.SSHSecretRev < 0,
			ValidateSSH(&c) != nil, r.SSH.Auth == SSHAuthAgent && r.SSHSecret != "":
			r.state = SSHStateInvalid
		case !keyOK, r.RouteAuth == "", slices.ContainsFunc([]string{r.RouteAuth, r.Password, r.SSHSecret},
			func(v string) bool { return strings.HasPrefix(v, aadPrefix) }):
			r.state = SSHStateNotAuthorized
		default:
			r.state = ""
		}
	}
}

// sshLoaded is what a load read of ssh_connections.json found.
type sshLoaded struct {
	present bool
	recs    []sshRecord
	err     error
	key     []byte
	keyErr  error
}

// sshDir is the SSH file's directory: configPath's, but never its "."
// fallback; without a per-user config directory SSH profiles are
// unavailable (contract).
func sshDir() (string, error) {
	if _, err := os.UserConfigDir(); err != nil {
		return "", fmt.Errorf("config: SSH profiles unavailable: %w", err)
	}
	return filepath.Dir(configPath()), nil
}

// loadSSH reads the SSH file, if any, opening no seal. withKey (Load) sweeps
// its stale temps and reads pgms.key through the policy (recovering an
// interrupted creation); otherwise nothing is written and the key only has
// to exist.
func loadSSH(withKey bool) (s sshLoaded) {
	dir, err := sshDir()
	if err != nil {
		s.err = err
		return s
	}
	if _, err := os.Lstat(filepath.Join(dir, sshFileName)); errors.Is(err, fs.ErrNotExist) {
		if withKey && hasSSHTemp(dir) {
			if p, err := OpenPrivateDir(dir); err == nil {
				p.removeStaleTemps(sshTempPattern)
				p.Close()
			}
		}
		return s
	}
	s.present = true
	p, err := OpenPrivateDir(dir)
	if err != nil {
		s.err, s.keyErr = err, err
		return s
	}
	defer p.Close()
	if withKey {
		p.removeStaleTemps(sshTempPattern)
	}
	sf, err := readSSHSettled(p)
	if err == nil && sf == nil {
		// Gone since the Lstat: refused, not read as no file.
		err = fmt.Errorf("%s disappeared while being read", p.name(sshFileName))
	}
	if withKey {
		s.key, s.keyErr = p.ReadKey()
	} else {
		_, s.keyErr = os.Lstat(filepath.Join(dir, keyFileName))
	}
	if err != nil {
		s.err = err
		return s
	}
	s.recs = sf.Connections
	markStates(s.recs, s.keyErr == nil)
	return s
}

var sshTempPattern = regexp.MustCompile(`^` + regexp.QuoteMeta(sshFileName) + `\.tmp[0-9]+$`)

// hasSSHTemp reports whether dir lists an SSH temp.
func hasSSHTemp(dir string) bool {
	entries, _ := os.ReadDir(dir)
	return slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return sshTempPattern.MatchString(e.Name()) })
}

// readSSHSettled is readSSHFile for a lock-free load, retried within the
// alias deadline while a save replaces the file under its open.
func readSSHSettled(p *PrivateDir) (*sshFile, error) {
	deadline := time.Now().Add(aliasLockDeadline)
	for {
		sf, err := readSSHFile(p)
		pe, ok := errors.AsType[*PolicyError](err)
		if !ok || pe.Rule != ruleChanged || !backoff(deadline) {
			return sf, err
		}
	}
}

// readSSHFile reads and decodes the SSH file through p; nil when absent.
// The version is decoded first, so a file of another version is refused as
// such whatever its other members hold.
func readSSHFile(p *PrivateDir) (*sshFile, error) {
	f, err := p.OpenPrivate(sshFileName)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(f)
	f.Close()
	if err != nil {
		return nil, err
	}
	var v struct {
		Version int `json:"version"`
	}
	if json.Unmarshal(data, &v) == nil && v.Version != sshFileVersion {
		return nil, &SSHFileVersionError{p.name(sshFileName), v.Version}
	}
	var sf sshFile
	if err := json.Unmarshal(data, &sf); err != nil {
		return nil, fmt.Errorf("%s did not parse: %w", p.name(sshFileName), err)
	}
	return &sf, nil
}

// sshFileExists reports whether dir may hold an SSH file; any error but
// not-exist counts as yes. Without a per-user config directory (sshDir)
// there is none.
func sshFileExists(dir string) bool {
	if _, err := sshDir(); err != nil {
		return false
	}
	_, err := os.Lstat(filepath.Join(dir, sshFileName))
	return !errors.Is(err, fs.ErrNotExist)
}

// legacySealed reports whether config.json may hold a v1: password; one
// that cannot be read or parsed counts as yes.
func legacySealed(path string) bool {
	data, err := fileutil.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		return true
	}
	cfg, err := decodeConfig(data)
	if err != nil && !isTypeError(err) {
		return true
	}
	return slices.ContainsFunc(cfg.Connections, func(e Connection) bool { return strings.HasPrefix(e.Password, aadPrefix) })
}

// sshOpKind is one of data-model §12's ops; reauthorize runs at once
// (Reauthorize) and is never queued.
type sshOpKind int

const (
	opInsert sshOpKind = iota
	opTouch
	opFields
	opSetSeal
	opClearSeal
	opProfile
	opDelete
)

// sshOp is one recorded change to an SSH record, addressed by id (a delete
// of an invalid record by row). The holders are re-entered secrets, sealed
// only on replay with the key; in memory only, dropped by the EndSave of a
// job that wrote the SSH file. A job that did not keeps them queued for the
// next Save.
type sshOp struct {
	kind           sshOpKind
	id             string
	row            rowHandle
	rec            sshRecord     // insert
	db, ssh        *SecretHolder // insert; set-seal uses ssh for either field
	dbField        bool          // set/clear-seal: password, else ssh_secret
	rev            int           // set/clear-seal: the revision last seen
	name, database string        // set-fields
	alias          string        // set-profile
	maxAllow       AllowClass    // set-profile
	at             time.Time
}

func (op *sshOp) drop() {
	for _, h := range []*SecretHolder{op.db, op.ssh} {
		if h != nil {
			h.Drop()
		}
	}
}

func (op *sshOp) commitsAlias() bool {
	return op.kind == opInsert && op.rec.Profile != "" || op.kind == opProfile && op.alias != ""
}

// apply replays op on recs. With no key (in memory) nothing is sealed: a
// set-seal then only moves the revision and Remember flag, and leaves the
// field empty until saved. taken reports an alias in use by another record
// or file; it drops the alias with an *AliasTakenError, which does not stop
// the replay, nor does ErrSSHRowChanged. Any other error does.
func (op *sshOp) apply(recs []sshRecord, key []byte, taken func(alias, id string) bool) ([]sshRecord, error) {
	if op.row.hash != "" {
		var at []int
		for j, r := range recs {
			if rowOf(r) == op.row.hash {
				at = append(at, j)
			}
		}
		switch {
		case len(at) == 0:
			return recs, nil // gone
		case len(at) != op.row.n:
			return recs, ErrSSHRowChanged
		}
		return slices.Delete(recs, at[0], at[0]+1), nil
	}
	if op.kind == opInsert {
		if slices.ContainsFunc(recs, func(r sshRecord) bool { return r.ID == op.id }) {
			return recs, nil
		}
		r := op.rec
		s := *r.SSH
		r.SSH = &s
		r.LastUsed = op.at.UTC().Format(time.RFC3339)
		var err error
		if r.Profile != "" && taken(r.Profile, r.ID) {
			err = &AliasTakenError{Alias: r.Profile}
			r.Profile, r.MaxAllow = "", ""
		}
		if key != nil {
			c := r.conn()
			var serr error
			if r.RouteAuth, serr = SealRoute(key, r.ID, RouteOf(&c)); serr != nil {
				return recs, serr
			}
		}
		for _, h := range []*SecretHolder{op.db, op.ssh} {
			if h == nil || !h.Remember() || len(h.Value()) == 0 {
				continue
			}
			if serr := r.setSeal(key, h); serr != nil {
				return recs, serr
			}
		}
		return append(recs, r), err
	}
	i := slices.IndexFunc(recs, func(r sshRecord) bool { return r.ID == op.id })
	if i < 0 || recs[i].raw != nil || recs[i].SSH == nil || slices.ContainsFunc(recs[i+1:], func(r sshRecord) bool { return r.ID == op.id }) {
		return recs, nil // gone, or no longer one valid record: dropped
	}
	r := &recs[i]
	switch op.kind {
	case opTouch:
		if op.at.After(r.lastUsed()) { // a delayed save never moves it back
			r.LastUsed = op.at.UTC().Format(time.RFC3339)
		}
	case opFields:
		r.Name, r.Database = op.name, op.database
	case opSetSeal, opClearSeal:
		rev := &r.SSHSecretRev
		if op.dbField {
			rev = &r.PasswordRev
		}
		if *rev != op.rev {
			return recs, nil // stale: discarded
		}
		if op.kind == opClearSeal {
			if op.dbField {
				r.Password, r.RememberPassword = "", false
			} else {
				r.SSHSecret, r.RememberSSHSecret = "", false
			}
			*rev = op.rev + 1
			return recs, nil
		}
		return recs, r.setSeal(key, op.ssh)
	case opProfile:
		if op.alias != "" && taken(op.alias, r.ID) {
			return recs, &AliasTakenError{Alias: op.alias}
		}
		r.Profile, r.MaxAllow = op.alias, op.maxAllow
		if op.alias == "" {
			r.MaxAllow = ""
		}
	case opDelete:
		return slices.Delete(recs, i, i+1), nil
	}
	return recs, nil
}

// setSeal seals h into its field with key (in memory, without one, the
// field is emptied), sets its Remember flag and moves its revision.
func (r *sshRecord) setSeal(key []byte, h *SecretHolder) error {
	field, remember, rev := &r.SSHSecret, &r.RememberSSHSecret, &r.SSHSecretRev
	if h.Kind() == SecretDBPassword {
		field, remember, rev = &r.Password, &r.RememberPassword, &r.PasswordRev
	}
	v := ""
	if key != nil {
		c := r.conn()
		var err error
		if v, err = SealSecret(key, h.Kind(), r.ID, RouteOf(&c), h.Value()); err != nil {
			return err
		}
	}
	*field, *remember = v, true
	*rev++
	return nil
}

// trimSSH drops the oldest unnamed records past MaxSavedConnections, by
// last_used (missing or unparsable is oldest); named ones stay.
func trimSSH(recs []sshRecord) []sshRecord {
	var unnamed []int
	for i, r := range recs {
		if r.Profile == "" {
			unnamed = append(unnamed, i)
		}
	}
	excess := len(unnamed) - MaxSavedConnections
	if excess <= 0 {
		return recs
	}
	slices.SortStableFunc(unnamed, func(a, b int) int { return recs[a].lastUsed().Compare(recs[b].lastUsed()) })
	drop := map[int]bool{}
	for _, i := range unnamed[:excess] {
		drop[i] = true
	}
	out := recs[:0:0]
	for i, r := range recs {
		if !drop[i] {
			out = append(out, r)
		}
	}
	return out
}

// direct is c's config.json entries, a copy.
func (c *Config) direct() []Connection {
	return slices.DeleteFunc(slices.Clone(c.Connections), func(e Connection) bool { return e.SSH != nil })
}

// relist sets Connections to direct, then the SSH records oldest first by
// last_used: each file's history in its own order, never compared. An
// invalid record gets its row handle.
func (c *Config) relist(direct []Connection) {
	rows := make([]string, len(c.sshRecs))
	seen := map[string]int{}
	for i, r := range c.sshRecs {
		if r.state == SSHStateInvalid {
			rows[i] = rowOf(r)
			seen[rows[i]]++
		}
	}
	order := make([]int, len(c.sshRecs))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return c.sshRecs[a].lastUsed().Compare(c.sshRecs[b].lastUsed()) })
	ssh := make([]Connection, 0, len(c.sshRecs))
	for _, i := range order {
		e := c.sshRecs[i].conn()
		if h := rows[i]; h != "" {
			e.sshRow = rowHandle{h, seen[h]}
		}
		ssh = append(ssh, e)
	}
	c.Connections = slices.Concat(direct, ssh)
}

func (c *Config) sshRecord(id string) *sshRecord {
	if i := slices.IndexFunc(c.sshRecs, func(r sshRecord) bool { return id != "" && r.ID == id && r.raw == nil }); i >= 0 {
		return &c.sshRecs[i]
	}
	return nil
}

// editable is record id for an id-based change: refused when missing or
// invalid (only DeleteSSHEntry applies to one).
func (c *Config) editable(id string) (*sshRecord, error) {
	r := c.sshRecord(id)
	switch {
	case r == nil:
		return nil, fmt.Errorf("%s: %w", id, ErrProfileNotFound)
	case r.state == SSHStateInvalid:
		return nil, invalid("record %s is invalid; it can only be deleted", id)
	}
	return r, nil
}

// queueSSH applies op in memory and records it for Save.
func (c *Config) queueSSH(op sshOp) {
	op.at = sshNow()
	c.sshRecs, _ = op.apply(c.sshRecs, nil, func(string, string) bool { return false })
	c.sshOps = append(c.sshOps, op)
	c.relist(c.direct())
}

// SSHError is why ssh_connections.json could not be loaded, nil if it
// loaded or is absent.
func (c *Config) SSHError() error { return c.sshErr }

// AddSSH records a fresh SSH draft's first save (insert): normalized, given
// a new record id unless it has one, validated (a refusal is the
// *SSHSettingsError), with the re-entered secrets the dialog's Remember
// boxes keep (copied; the caller may Drop its holders). Save seals them.
func (c *Config) AddSSH(conn Connection, db, ssh *SecretHolder) (Connection, error) {
	op, err := c.insertSSH(conn, db, ssh)
	if err != nil {
		return Connection{}, err
	}
	c.queueSSH(op)
	return c.sshRecord(op.id).conn(), nil
}

// DraftSSH is AddSSH's checks without the insert: the record conn would
// become, nothing recorded, so a draft stays unsaved until its first
// successful connect.
func (c *Config) DraftSSH(conn Connection, db, ssh *SecretHolder) (Connection, error) {
	op, err := c.insertSSH(conn, db, ssh)
	if err != nil {
		return Connection{}, err
	}
	op.drop()
	return op.rec.conn(), nil
}

// insertSSH is AddSSH's insert op for conn, checked.
func (c *Config) insertSSH(conn Connection, db, ssh *SecretHolder) (sshOp, error) {
	if c.sshErr != nil {
		return sshOp{}, c.sshErr
	}
	if conn.SSH != nil {
		s := *conn.SSH
		conn.SSH = &s
	}
	NormalizeSSH(&conn)
	if conn.RecordID == "" {
		conn.RecordID = newRecordID()
	}
	if err := ValidateSSH(&conn); err != nil {
		return sshOp{}, err
	}
	if err := checkSecrets(&conn, db, ssh); err != nil {
		return sshOp{}, err
	}
	if slices.ContainsFunc(c.sshRecs, func(r sshRecord) bool { return r.ID == conn.RecordID }) {
		return sshOp{}, fmt.Errorf("config: record %s already exists", conn.RecordID)
	}
	if err := c.checkAlias(conn.Profile, conn.MaxAllow, -1, true); err != nil {
		return sshOp{}, err
	}
	name := conn.Name
	if name == conn.GeneratedName() {
		name = ""
	}
	if err := c.checkSSHName(name, conn.RecordID); err != nil {
		return sshOp{}, err
	}
	op := sshOp{kind: opInsert, id: conn.RecordID, db: cloneSecret(db), ssh: cloneSecret(ssh), rec: sshRecord{
		ID: conn.RecordID, Name: name, Profile: conn.Profile, Host: conn.Host, Port: conn.Port, Database: conn.Database,
		User: conn.User, SSLMode: conn.SSLMode, SSLRootCert: conn.SSLRootCert, ExtraProperties: conn.ExtraProperties,
		MaxAllow: conn.MaxAllow, SSH: conn.SSH,
	}}
	if conn.Profile == "" {
		op.rec.MaxAllow = ""
	}
	return op, nil
}

// cloneSecret copies h for the save queue, nil unless h is remembered and
// non-empty: only such a secret is ever sealed.
func cloneSecret(h *SecretHolder) *SecretHolder {
	if h == nil || !h.Remember() || len(h.Value()) == 0 {
		return nil
	}
	return NewSecret(h.Kind(), bytes.Clone(h.Value()), true)
}

// sshSecretKind is the SSH secret each auth takes.
var sshSecretKind = map[SSHAuth]SecretKind{SSHAuthPassword: SecretSSHPassword, SSHAuthKey: SecretSSHPassphrase}

// checkSecrets refuses re-entered secrets of the wrong kind for conn: db
// must be a database password, ssh the secret of its SSH auth.
func checkSecrets(conn *Connection, db, ssh *SecretHolder) error {
	var auth SSHAuth
	if conn.SSH != nil {
		auth = conn.SSH.Auth
	}
	switch {
	case db != nil && db.Kind() != SecretDBPassword:
		return fmt.Errorf("config: a %s is not a database password", db.Kind())
	case ssh != nil && ssh.Kind() != sshSecretKind[auth]:
		return invalid("a %s is not a secret of %s authentication", ssh.Kind(), auth)
	}
	return nil
}

// checkAlias is the check of a new alias (none: no check) for an entry of
// config.json or, ssh, of the SSH file, against every entry but
// c.Connections[self]: no alias held again, ignoring case, and none equal to
// a name a lookup would match in the other file, or in either for an SSH
// alias. config.json's own names are not checked, as before SSH profiles.
func (c *Config) checkAlias(name string, maxAllow AllowClass, self int, ssh bool) error {
	if err := ValidateProfileName(name); err != nil || name == "" {
		return err
	}
	if !slices.Contains(AllAllowClasses(), maxAllow) {
		return fmt.Errorf("unknown operation class %q", maxAllow)
	}
	for j, e := range c.Connections {
		if j != self && (strings.EqualFold(e.Profile, name) || (ssh || e.SSH != nil) && strings.EqualFold(e.Name, name)) {
			return &AliasTakenError{name, e.GeneratedName()}
		}
	}
	return nil
}

// checkSSHName refuses an SSH record's explicit name (none: no check) that
// another lookup would match: a direct alias or name, or another SSH
// record's alias.
func (c *Config) checkSSHName(name, self string) error {
	for _, e := range c.Connections {
		if name != "" && (e.SSH == nil && (strings.EqualFold(e.Profile, name) || strings.EqualFold(e.Name, name) || strings.EqualFold(e.GeneratedName(), name)) ||
			e.SSH != nil && e.RecordID != self && strings.EqualFold(e.Profile, name)) {
			return fmt.Errorf("config: the name %q is already used by %s: %w", name, e.GeneratedName(), ErrProfileAmbiguous)
		}
	}
	return nil
}

// TouchSSH records a reconnect of record id: its last_used, nothing else.
func (c *Config) TouchSSH(id string) bool {
	if _, err := c.editable(id); err != nil {
		return false
	}
	c.queueSSH(sshOp{kind: opTouch, id: id})
	return true
}

// SetSSHFields sets record id's name and database, the fields outside its
// route.
func (c *Config) SetSSHFields(id, name, database string) error {
	r, err := c.editable(id)
	if err != nil {
		return err
	}
	if strings.IndexByte(name+database, 0) >= 0 {
		return invalid("name and database cannot contain a NUL byte")
	}
	cur := r.conn()
	next := cur
	next.Database = database
	if name == cur.GeneratedName() || name == next.GeneratedName() {
		name = "" // generated: stays so
	}
	if err := c.checkSSHName(name, id); err != nil {
		return err
	}
	c.queueSSH(sshOp{kind: opFields, id: id, name: name, database: database})
	return nil
}

// SetSSHSecret applies h's Remember box to record id's secret of its kind
// (a database password, or the SSH password or passphrase of its auth): a
// copy of a remembered, non-empty h is sealed; otherwise the seal and its
// Remember flag are cleared. It replays only over the revision seen now, so
// a stale set never undoes a later clear.
func (c *Config) SetSSHSecret(id string, h *SecretHolder) error {
	if h == nil {
		return invalid("no secret given")
	}
	r, err := c.editable(id)
	if err != nil {
		return err
	}
	op := sshOp{kind: opSetSeal, id: id, dbField: h.Kind() == SecretDBPassword, rev: r.SSHSecretRev}
	if op.dbField {
		op.rev = r.PasswordRev
	} else if h.Kind() != sshSecretKind[r.SSH.Auth] {
		return invalid("a %s is not a secret of %s authentication", h.Kind(), r.SSH.Auth)
	}
	if op.ssh = cloneSecret(h); op.ssh == nil {
		op.kind = opClearSeal
	}
	c.queueSSH(op)
	return nil
}

// DeleteSSH removes record id and its seals; an invalid one only by its
// row (DeleteSSHEntry).
func (c *Config) DeleteSSH(id string) bool {
	if _, err := c.editable(id); err != nil {
		return false
	}
	// A draft never saved leaves nothing to replay, not even an insert
	// that cannot be sealed; ops a running save took are its own.
	if c.saving == nil && slices.ContainsFunc(c.sshOps, func(op sshOp) bool { return op.kind == opInsert && op.id == id }) {
		c.sshOps = slices.DeleteFunc(c.sshOps, func(op sshOp) bool {
			if op.id == id {
				op.drop()
			}
			return op.id == id
		})
	}
	c.queueSSH(sshOp{kind: opDelete, id: id})
	return true
}

// DeleteSSHEntry removes the SSH record e lists: by id, or an invalid one,
// whose id may be missing or shared, by its row handle, refused unless the
// rows identical to it are still as many as when e was listed.
func (c *Config) DeleteSSHEntry(e Connection) bool {
	if e.SSHState != SSHStateInvalid {
		return c.DeleteSSH(e.RecordID)
	}
	n := 0
	for _, r := range c.sshRecs {
		if e.sshRow.hash != "" && rowOf(r) == e.sshRow.hash {
			n++
		}
	}
	if n == 0 || n != e.sshRow.n {
		return false
	}
	c.queueSSH(sshOp{kind: opDelete, row: e.sshRow})
	return true
}

// SetSSHProfile names record id, as SetProfile names an entry (checkAlias).
func (c *Config) SetSSHProfile(id, name string, maxAllow AllowClass) error {
	i := slices.IndexFunc(c.Connections, func(e Connection) bool { return e.SSH != nil && e.RecordID == id })
	if i < 0 {
		return fmt.Errorf("%s: %w", id, ErrProfileNotFound)
	}
	if _, err := c.editable(id); err != nil {
		return err
	}
	if err := c.checkAlias(name, maxAllow, i, true); err != nil {
		return err
	}
	c.queueSSH(sshOp{kind: opProfile, id: id, alias: name, maxAllow: maxAllow})
	return nil
}

// SSHSealsOf is record id's seals as loaded, for AuthorizeRoute and
// OpenCredentials.
func (c *Config) SSHSealsOf(id string) (SSHSeals, bool) {
	r := c.sshRecord(id)
	if r == nil {
		return SSHSeals{}, false
	}
	return SSHSeals{RouteAuth: r.RouteAuth, Password: r.Password, SSHSecret: r.SSHSecret}, true
}

// SSHRecordSnapshot is a record as it was when a Re-authorize confirmation
// was raised.
type SSHRecordSnapshot struct{ rec sshRecord }

// SSHSnapshot captures record id for Reauthorize.
func (c *Config) SSHSnapshot(id string) (SSHRecordSnapshot, bool) {
	r, err := c.editable(id)
	if err != nil {
		return SSHRecordSnapshot{}, false
	}
	return SSHRecordSnapshot{snapshotOf(*r)}, true
}

// snapshotOf is r as compared by Reauthorize: every field but last_used.
func snapshotOf(r sshRecord) sshRecord {
	if r.SSH != nil {
		s := *r.SSH
		r.SSH = &s
	}
	r.LastUsed, r.state = "", ""
	return r
}

// ReauthJob is a Reauthorize: it replaces the record old was taken of by a
// new record for intent's route (a new id, a fresh route_auth, the
// re-entered db and ssh secrets the Remember boxes keep), carrying over the
// current alias, name, max_allow and last_used, all in one write under the
// SSH file lock. It writes nothing when the record is gone or changed since
// old, or when precheck (run under the lock, after the compare) fails;
// ErrLockBusy from precheck retries within the 5 s deadline, then
// ErrSettingsBusy. It is refused, as Save is, beside an unreadable
// config.json, and with ErrSettingsBusy while a SaveJob is in flight. Taken
// by BeginReauthorize on c's goroutine, its write runs off it (Run, which
// touches no Config), and EndReauthorize adopts it. No save may start
// between Begin and End.
type ReauthJob struct {
	old      SSHRecordSnapshot
	intent   Connection
	db, ssh  *SecretHolder
	precheck func() error
	conn     Connection
	recs     []sshRecord // the file as written, or as read when it changed
	err      error
}

// BeginReauthorize checks and captures a Reauthorize on c's goroutine.
func (c *Config) BeginReauthorize(old SSHRecordSnapshot, intent Connection, db, ssh *SecretHolder, precheck func() error) (*ReauthJob, error) {
	switch {
	case c.readOnly:
		return nil, errors.New("config: loaded read-only")
	case c.unreadable != nil:
		return nil, fmt.Errorf("config: not saving — config.json could not be read at startup: %w", c.unreadable)
	case c.saving != nil:
		return nil, ErrSettingsBusy
	}
	if intent.SSH != nil {
		s := *intent.SSH
		intent.SSH = &s
	}
	NormalizeSSH(&intent)
	if err := checkSecrets(&intent, db, ssh); err != nil {
		return nil, err
	}
	return &ReauthJob{old: old, intent: intent, db: db, ssh: ssh, precheck: precheck}, nil
}

// Run is the job's locked compare, precheck, seal and write.
func (j *ReauthJob) Run() {
	dir, err := sshDir()
	if err != nil {
		j.err = err
		return
	}
	p, err := OpenPrivateDir(dir)
	if err != nil {
		j.err = err
		return
	}
	defer p.Close()
	deadline := time.Now().Add(aliasLockDeadline)
	for {
		f, err := p.lockOnce(sshLockName, openLock)
		if err == nil {
			j.conn, j.recs, err = j.run(p)
			f.Close()
		}
		if errors.Is(err, ErrLockBusy) {
			if !backoff(deadline) {
				j.err = ErrSettingsBusy
				return
			}
			continue
		}
		j.err = err
		return
	}
}

// EndReauthorize adopts a run job on c's goroutine: the records it wrote,
// or those it read when the record had changed, with c's pending ops
// replayed onto them.
func (c *Config) EndReauthorize(j *ReauthJob) (Connection, error) {
	if j.recs != nil {
		c.sshRecs = j.recs
		for _, op := range c.sshOps {
			c.sshRecs, _ = op.apply(c.sshRecs, nil, func(string, string) bool { return false })
		}
		c.relist(c.direct())
	}
	return j.conn, j.err
}

// run is Run's work under the SSH file lock.
func (j *ReauthJob) run(p *PrivateDir) (Connection, []sshRecord, error) {
	old, intent := j.old, j.intent
	sf, err := readSSHFile(p)
	if err != nil {
		return Connection{}, nil, err
	}
	if sf == nil {
		return Connection{}, nil, fmt.Errorf("%s: %w", old.rec.ID, ErrProfileNotFound)
	}
	i := slices.IndexFunc(sf.Connections, func(r sshRecord) bool { return r.ID == old.rec.ID })
	if i < 0 || sf.Connections[i].raw != nil || !sameRecord(snapshotOf(sf.Connections[i]), old.rec) ||
		slices.ContainsFunc(sf.Connections[i+1:], func(r sshRecord) bool { return r.ID == old.rec.ID }) {
		_, kerr := os.Lstat(filepath.Join(p.path, keyFileName))
		markStates(sf.Connections, kerr == nil)
		return Connection{}, sf.Connections, ErrProfileChanged
	}
	if j.precheck != nil {
		if err := j.precheck(); err != nil {
			return Connection{}, nil, err
		}
	}
	cur := sf.Connections[i]
	intent.RecordID = newRecordID()
	if err := ValidateSSH(&intent); err != nil {
		return Connection{}, nil, err
	}
	key, err := p.CreateKeyIfAbsent(true)
	if err != nil {
		return Connection{}, nil, err
	}
	r := sshRecord{
		ID: intent.RecordID, Name: cur.Name, Profile: cur.Profile, Host: intent.Host, Port: intent.Port,
		Database: intent.Database, User: intent.User, SSLMode: intent.SSLMode, SSLRootCert: intent.SSLRootCert,
		ExtraProperties: intent.ExtraProperties, MaxAllow: cur.MaxAllow, LastUsed: cur.LastUsed, SSH: intent.SSH,
	}
	rc := r.conn()
	if r.RouteAuth, err = SealRoute(key, r.ID, RouteOf(&rc)); err != nil {
		return Connection{}, nil, err
	}
	for _, h := range []*SecretHolder{j.db, j.ssh} {
		if h != nil && h.Remember() && len(h.Value()) > 0 {
			if err := r.setSeal(key, h); err != nil {
				return Connection{}, nil, err
			}
		}
	}
	recs := slices.Clone(sf.Connections)
	recs[i] = r
	data, err := json.MarshalIndent(&sshFile{sshFileVersion, recs}, "", "  ")
	if err != nil {
		return Connection{}, nil, err
	}
	if err := p.Publish(sshFileName, data); err != nil {
		return Connection{}, nil, err
	}
	markStates(recs, true) // run read or created the key
	return r.conn(), recs, nil
}

// backoff sleeps 20–100 ms, clipped to deadline; false once it has passed.
func backoff(deadline time.Time) bool {
	left := time.Until(deadline)
	if left <= 0 {
		return false
	}
	time.Sleep(min(left, 20*time.Millisecond+rand.N(80*time.Millisecond)))
	return time.Now().Before(deadline)
}

// runSSH is Run's SSH part: the ops replayed on ssh_connections.json under
// its OS lock, and for an alias commit under config.json's legacy lock
// first.
func (j *SaveJob) runSSH(dir string) error {
	if len(j.sshOps) == 0 {
		return nil
	}
	if _, err := sshDir(); err != nil {
		return err
	}
	p, err := OpenPrivateDir(dir)
	if err != nil {
		return err
	}
	defer p.Close()
	if !slices.ContainsFunc(j.sshOps, func(op sshOp) bool { return op.commitsAlias() }) {
		f, err := p.Lock(sshLockName, aliasLockDeadline)
		if errors.Is(err, ErrLockBusy) {
			return ErrSettingsBusy
		}
		if err != nil {
			return err
		}
		defer f.Close()
		return j.replaySSH(p, nil, false)
	}
	path := j.path
	if r, err := filepath.EvalSymlinks(path); err == nil {
		path = r // as gokit's WithLock names the lock
	}
	deadline := time.Now().Add(aliasLockDeadline)
	for {
		if err := j.aliasTry(p, path); !errors.Is(err, errRetry) {
			return err
		}
		if !backoff(deadline) {
			return ErrSettingsBusy
		}
	}
}

// aliasTry is one alias-commit attempt: the legacy lock tried, then the SSH
// lock tried, then the replay with the final age check; errRetry releases
// both.
func (j *SaveJob) aliasTry(p *PrivateDir, path string) error {
	l, err := tryLegacyLock(path)
	if err != nil {
		return err
	}
	defer l.release()
	f, err := p.lockOnce(sshLockName, openLock)
	if errors.Is(err, ErrLockBusy) {
		return errRetry
	}
	if err != nil {
		return err
	}
	defer f.Close()
	return j.replaySSH(p, l.check, true)
}

// directNames is takenNames of config.json with the job's own ops applied,
// so an alias this save moves off a direct entry is free for an SSH one;
// a direct alias recs (the SSH file's, with the job's SSH ops applied)
// still holds as a name is skipped, as mergeAndWrite will refuse it.
func (j *SaveJob) directNames(recs []sshRecord) (map[string]bool, error) {
	data, err := fileutil.ReadFile(j.path)
	if errors.Is(err, fs.ErrNotExist) {
		data, err = []byte("{}"), nil
	}
	if err != nil {
		return nil, err
	}
	cfg, err := decodeConfig(data)
	if err != nil && !isTypeError(err) {
		return nil, fmt.Errorf("config: %s did not parse: %w", j.path, err)
	}
	cp := slices.Clone(recs)
	for _, op := range j.sshOps {
		cp, _ = op.apply(cp, nil, func(string, string) bool { return false })
	}
	held := sshNames(cp)
	for _, op := range j.ops {
		if op.profile == nil || op.profile.name == "" || !held[strings.ToLower(op.profile.name)] {
			cfg.Connections = op.applyTo(cfg.Connections)
		}
	}
	return takenNames(cfg.Connections), nil
}

// sshNames is takenNames of the SSH file's records.
func sshNames(recs []sshRecord) map[string]bool {
	list := make([]Connection, len(recs))
	for i := range recs {
		list[i] = recs[i].conn()
	}
	return takenNames(list)
}

// takenNames is list's aliases and names, lower-cased: what an alias of the
// other file may not be (checkAlias).
func takenNames(list []Connection) map[string]bool {
	names := map[string]bool{}
	for _, e := range list {
		for _, v := range []string{e.Profile, e.Name} {
			if v != "" {
				names[strings.ToLower(v)] = true
			}
		}
	}
	return names
}

// replaySSH replays the job's ops on the SSH file as it is now and
// publishes it, calling before right before the rename. The key is read,
// or created if no seal exists in either file, only when an op seals. An
// alias may not be another record's alias or name, nor, for an alias
// commit (aliases), one of config.json's (directNames).
func (j *SaveJob) replaySSH(p *PrivateDir, before func() error, aliases bool) error {
	sf, err := readSSHFile(p)
	if err != nil {
		return err
	}
	if sf == nil {
		sf = &sshFile{Version: sshFileVersion}
	}
	var names map[string]bool
	if aliases {
		if names, err = j.directNames(sf.Connections); err != nil {
			return err
		}
	}
	var key []byte
	if slices.ContainsFunc(j.sshOps, func(op sshOp) bool { return op.kind == opInsert || op.kind == opSetSeal }) {
		sealsExist := slices.ContainsFunc(sf.Connections, func(r sshRecord) bool { return r.sealed() }) || legacySealed(j.path)
		if key, err = p.CreateKeyIfAbsent(sealsExist); err != nil {
			return err
		}
	}
	recs := sf.Connections
	taken := func(alias, id string) bool {
		return names[strings.ToLower(alias)] || slices.ContainsFunc(recs, func(r sshRecord) bool {
			return r.ID != id && (strings.EqualFold(r.Profile, alias) || strings.EqualFold(r.Name, alias))
		})
	}
	var refused []error
	for _, op := range j.sshOps {
		if recs, err = op.apply(recs, key, taken); err != nil {
			if _, ok := errors.AsType[*AliasTakenError](err); !ok && !errors.Is(err, ErrSSHRowChanged) {
				return err
			}
			refused = append(refused, err)
		}
	}
	recs = trimSSH(recs)
	data, err := json.MarshalIndent(&sshFile{sshFileVersion, recs}, "", "  ")
	if err != nil {
		return err
	}
	if err := p.publish(sshFileName, data, before); err != nil {
		return err
	}
	keyOK := key != nil
	if !keyOK {
		_, err := os.Lstat(filepath.Join(p.path, keyFileName))
		keyOK = err == nil
	}
	markStates(recs, keyOK)
	j.sshMerged, j.sshWritten = recs, true
	return errors.Join(refused...)
}

// lockSSHNames takes the SSH file's lock for a direct alias commit, under
// config.json's, and returns its takenNames; a file of another version has
// none this build can read. unread is why the directory, the lock or a file
// that is there could not be used (f nil but for the file): no alias can be
// checked against it. err is only ErrSettingsBusy.
func lockSSHNames(dir string) (f *os.File, names map[string]bool, unread, err error) {
	p, err := OpenPrivateDir(dir)
	if err != nil {
		return nil, nil, err, nil
	}
	defer p.Close()
	f, err = p.Lock(sshLockName, aliasLockDeadline)
	if errors.Is(err, ErrLockBusy) {
		return nil, nil, nil, ErrSettingsBusy
	}
	if err != nil {
		return nil, nil, err, nil
	}
	sf, err := readSSHFile(p)
	if _, ok := errors.AsType[*SSHFileVersionError](err); ok || sf == nil && err == nil {
		return f, nil, nil, nil
	}
	if err != nil {
		return f, nil, err, nil
	}
	return f, sshNames(sf.Connections), nil, nil
}

// legacyLock is config.json's gokit lock (fileutil.WithLock's format: an
// O_EXCL file holding "<pid> <random>"), try-acquired by an SSH alias
// commit, which must not wait WithLock's 10 s. Created by path, it is
// checked and removed through d, no-follow, by file identity.
type legacyLock struct {
	d           fsDir
	name, token string
	id          fileID
	mtime       time.Time
}

// legacyFile is what is read of a legacy lock file through a no-follow
// handle.
type legacyFile struct {
	id    fileID
	mtime time.Time
	token string
}

func legacyStat(d fsDir, name string) (legacyFile, error) {
	f, err := d.open(name, openRead)
	if err != nil {
		return legacyFile{}, err
	}
	defer f.Close()
	facts, err := d.stat(f)
	if err != nil {
		return legacyFile{}, err
	}
	fi, err := f.Stat()
	if err != nil {
		return legacyFile{}, err
	}
	b, err := io.ReadAll(io.LimitReader(f, 256))
	return legacyFile{facts.id, fi.ModTime(), string(b)}, err
}

// staleFile is name's file, if older than age.
func staleFile(d fsDir, name string, age time.Duration) (legacyFile, bool) {
	lf, err := legacyStat(d, name)
	return lf, err == nil && legacyNow().Sub(lf.mtime) > age
}

// tryLegacyLock takes path's legacy lock once, or errRetry: standing back
// while gokit's priority marker or another breaker's lock.break is fresh,
// breaking only a stale lock, by gokit's rule.
func tryLegacyLock(path string) (*legacyLock, error) {
	d, err := prims.openDir(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	l, err := takeLegacyLock(d, path+".lock")
	if err != nil {
		d.close()
	}
	return l, err
}

func takeLegacyLock(d fsDir, lock string) (*legacyLock, error) {
	name := filepath.Base(lock)
	if w, err := legacyStat(d, name+".wait"); err == nil {
		if legacyNow().Sub(w.mtime) <= legacyWaitStale {
			return nil, errRetry
		}
		d.remove(name+".wait", sameFile(w.id))
	}
	token := strconv.Itoa(os.Getpid()) + " " + crand.Text()
	create := func() (bool, error) {
		if err := fsStep("legacylock", lock); err != nil {
			return false, err
		}
		return createLegacyFile(lock, token)
	}
	took, err := create()
	if errors.Is(err, fs.ErrPermission) && absent(lock) {
		took, err = create() // a delete-pending lock may have just gone
	}
	if errors.Is(err, fs.ErrPermission) && !absent(lock) {
		took, err = false, nil // Windows: a delete-pending lock is contention
	}
	if err != nil {
		return nil, err // denied with no lock there: the directory refuses
	}
	if !took {
		if _, ok := staleFile(d, name, legacyLockStale); ok {
			breakLegacyLock(d, lock, token)
		}
		return nil, errRetry
	}
	lf, err := legacyStat(d, name)
	if err != nil || lf.token != token {
		return nil, errRetry
	}
	l := &legacyLock{d: d, name: name, token: token, id: lf.id, mtime: lf.mtime}
	if b, err := legacyStat(d, name+".break"); err == nil && legacyNow().Sub(b.mtime) <= legacyLockStale {
		l.unlock() // another process is breaking a lock it saw stale
		return nil, errRetry
	}
	return l, nil
}

func absent(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, fs.ErrNotExist)
}

func createLegacyFile(path, token string) (bool, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, werr := f.WriteString(token)
	if err := errors.Join(werr, f.Close()); err != nil {
		os.Remove(path)
		return false, err
	}
	return true, nil
}

// breakLegacyLock removes a stale lock under lock.break, re-checking
// staleness inside it (gokit's breakStaleLock); each removal only of the
// file just checked.
func breakLegacyLock(d fsDir, lock, token string) {
	name := filepath.Base(lock)
	took, err := createLegacyFile(lock+".break", token)
	if err != nil || !took {
		if err == nil {
			if b, ok := staleFile(d, name+".break", legacyLockStale); ok {
				d.remove(name+".break", sameFile(b.id))
			}
		}
		return
	}
	b, err := legacyStat(d, name+".break")
	if err != nil || b.token != token {
		return
	}
	defer d.remove(name+".break", sameFile(b.id))
	if lf, ok := staleFile(d, name, legacyLockStale); ok {
		d.remove(name, sameFile(lf.id))
	}
}

// check is the final age check before the SSH file's rename: the lock is
// still the file this commit created, with its mtime and token, and younger
// than legacyLockMaxAge. A mitigation, not a fence.
func (l *legacyLock) check() error {
	lf, err := legacyStat(l.d, l.name)
	if err != nil || lf.id != l.id || !lf.mtime.Equal(l.mtime) || lf.token != l.token || legacyNow().Sub(lf.mtime) >= legacyLockMaxAge {
		return errRetry
	}
	return nil
}

func (l *legacyLock) release() {
	defer l.d.close()
	l.unlock()
}

// unlock removes the lock while it is the file this commit created,
// retrying a remove refused by a transient handle for up to 2 s.
func (l *legacyLock) unlock() {
	if lf, err := legacyStat(l.d, l.name); err != nil || lf.id != l.id || lf.token != l.token {
		return
	}
	if fsStep("unlock", l.name) != nil {
		return
	}
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		err := l.d.remove(l.name, sameFile(l.id))
		if _, replaced := errors.AsType[*PolicyError](err); err == nil || replaced || errors.Is(err, fs.ErrNotExist) || time.Now().After(deadline) {
			return
		}
	}
}

// LoadMetadata reads both files' profiles for a name lookup, opening no
// seal and reading no key: config.json's passwords stay sealed
// (PasswordUnreadable), SSH records unauthorized. Nothing is written; Save
// refuses. An unreadable config.json is an error; an unloadable SSH file
// leaves no SSH profile (SSHError).
func LoadMetadata() (*Config, error) {
	path := configPath()
	cfg := defaultConfig()
	data, err := fileutil.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		cfg.readOnly = true
		return cfg, fmt.Errorf("config: %s could not be read: %w", path, err)
	default:
		if cfg, err = decodeConfig(data); err != nil && !isTypeError(err) {
			cfg.readOnly = true
			return cfg, fmt.Errorf("config: %s did not parse: %w", path, err)
		}
	}
	cfg.readOnly = true
	cfg.keepSealed()
	s := loadSSH(false)
	cfg.sshRecs = s.recs
	if s.present {
		// No file, or no config directory to hold one: no SSH profiles.
		cfg.sshErr = s.err
	}
	cfg.relist(cfg.Connections)
	return cfg, nil
}

// sameRecord compares two snapshots as serialised, raw bytes included.
func sameRecord(a, b sshRecord) bool {
	aj, _ := json.Marshal(a)
	bj, _ := json.Marshal(b)
	return bytes.Equal(aj, bj)
}
