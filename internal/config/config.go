// Package config holds persistent application state (saved connections,
// settings).
//
// Copied from gossms internal/config at 765e0891e2a3 and adapted to
// PostgreSQL: a connection is libpq's host, port, database, user, service and
// TLS settings, with no auth-method table (the server picks the method) and no
// legacy formats to read.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/radix29/gokit/fileutil"
	"github.com/radix29/gokit/secret"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/version"
)

// IconStyle selects the Object Explorer icon glyph set; the zero value is the default.
type IconStyle int

const (
	IconStyleEmoji IconStyle = iota
	IconStyleSymbols
	IconStylePortable
	IconStyleNone
)

// IconStyleName returns the Options dialog label for s.
func IconStyleName(s IconStyle) string {
	switch s {
	case IconStyleSymbols:
		return "Symbols"
	case IconStylePortable:
		return "Portable"
	case IconStyleNone:
		return "None"
	default:
		return "Emoji"
	}
}

// AllIconStyles returns the icon styles in Options-dialog order.
func AllIconStyles() []IconStyle {
	return []IconStyle{IconStyleEmoji, IconStyleSymbols, IconStylePortable, IconStyleNone}
}

// ColorTheme selects the UI palette; the zero value is the default.
type ColorTheme int

const (
	ThemeDark ColorTheme = iota
	ThemeLight
	// ThemeMCRetro is the original "Midnight Commander" theme, numbered as in
	// gossms so the two apps' themes read alike.
	ThemeMCRetro
	ThemeMC
	// ThemeClassic is SSMS 2012/2014's look (the Visual Studio 2010 shell).
	ThemeClassic
	// ThemeNorton is Norton Commander 5's colour mode.
	ThemeNorton
)

// ColorThemeName returns the Options dialog label for t.
func ColorThemeName(t ColorTheme) string {
	switch t {
	case ThemeLight:
		return "Light"
	case ThemeClassic:
		return "Classic"
	case ThemeMC:
		return "Midnight"
	case ThemeMCRetro:
		return "Midnight Blue"
	case ThemeNorton:
		return "Norton"
	}
	return "Dark"
}

// AllColorThemes returns the color themes in Options-dialog order.
func AllColorThemes() []ColorTheme {
	return []ColorTheme{ThemeDark, ThemeLight, ThemeClassic, ThemeMC, ThemeMCRetro, ThemeNorton}
}

// TreeStyle is how Object Explorer draws its hierarchy.
type TreeStyle int

const (
	// TreeStylePlus draws "[+]"/"[-]" expanders indented by depth.
	TreeStylePlus TreeStyle = iota + 1
	// TreeStyleLines draws mc-style connected branches ("├", "└").
	TreeStyleLines
)

// TreeStyleName returns the Options dialog label for s.
func TreeStyleName(s TreeStyle) string {
	if s == TreeStyleLines {
		return "lines"
	}
	return "[+]"
}

// AllTreeStyles returns the tree styles in Options-dialog order.
func AllTreeStyles() []TreeStyle {
	return []TreeStyle{TreeStylePlus, TreeStyleLines}
}

// DefaultTreeStyle is t's tree style when none is saved for it: lines for the
// mc themes and Norton (NC's tree panel), [+] for the rest.
func DefaultTreeStyle(t ColorTheme) TreeStyle {
	if t == ThemeMC || t == ThemeMCRetro || t == ThemeNorton {
		return TreeStyleLines
	}
	return TreeStylePlus
}

// TreeStyleFor returns the tree style saved for theme t, or its default.
func (c *Config) TreeStyleFor(t ColorTheme) TreeStyle {
	if s, ok := c.TreeStyles[t]; ok && (s == TreeStylePlus || s == TreeStyleLines) {
		return s
	}
	return DefaultTreeStyle(t)
}

// SetTreeStyle saves s as theme t's tree style. Its default is stored as no
// entry, so a theme left on its default follows a later change of default.
func (c *Config) SetTreeStyle(t ColorTheme, s TreeStyle) {
	if s == DefaultTreeStyle(t) {
		delete(c.TreeStyles, t)
		if len(c.TreeStyles) == 0 {
			c.TreeStyles = nil
		}
		return
	}
	if c.TreeStyles == nil {
		c.TreeStyles = make(map[ColorTheme]TreeStyle)
	}
	c.TreeStyles[t] = s
}

// DefaultPort is the port a zero Port is spelled as in names and keys. A zero
// Port dials with whatever the service, PGPORT or libpq's default supply
// (pgmo.ConnectionOptions.Port), which is 5432 unless one of them says
// otherwise.
const DefaultPort = 5432

// AuthMethod is runtime-only; saved connections always use ordinary authentication.
type AuthMethod int

const (
	AuthPassword AuthMethod = iota
	AuthEntraMFA
	AuthEntraDeviceCode
)

// Connection is one saved server connection, the Connect dialog's fields
// (P7.5). Password is plaintext in memory; Load and Save encrypt at the JSON
// boundary (see secret.go).
//
// An empty field defers to libpq's chain, as in pgmo.ConnectionOptions: the
// service's entry, then the environment, then the default. A Connection String
// typed in the dialog is parsed into these fields, never stored whole, so a
// password in it is sealed like any other.
type Connection struct {
	AuthMethod AuthMethod `json:"-"`
	Name       string     `json:"name"`
	// Host is a host name, an IP address, a Unix-domain socket directory or a
	// comma-separated list of them, as libpq's host.
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Database string `json:"database"`
	User     string `json:"user"`
	Password string `json:"password"`
	// Service names an entry in the connection service file
	// (~/.pg_service.conf), D7.
	Service string `json:"service,omitempty"`
	// SSLMode is libpq's sslmode; empty defers (libpq's default is prefer).
	SSLMode pgmo.SSLMode `json:"sslmode,omitempty"`
	// SSLRootCert is the CA file verify-ca and verify-full check against.
	SSLRootCert string `json:"sslrootcert,omitempty"`
	// ExtraProperties is the Custom Properties tab: runtime parameters as
	// key=value pairs (pgmo.ConnectionOptions.Params).
	ExtraProperties string `json:"extra_properties,omitempty"`

	// SSH, RecordID (the record's id) and SSHState are an SSH profile's,
	// filled from ssh_connections.json; never in config.json. No SSH secret
	// lives here.
	SSH      *SSHSettings `json:"-"`
	RecordID string       `json:"-"`
	SSHState SSHState     `json:"-"`
	// sshRow addresses an SSH record its id cannot (an invalid one) for
	// DeleteSSHEntry (rowHandle).
	sshRow rowHandle

	// RememberPassword is the Connect dialog's "Remember Password" box: the
	// password is written to config.json only when set (see AddOrUpdate). Absent
	// from connectionAAD so toggling it doesn't invalidate a sealed password
	// (secret.go).
	RememberPassword bool `json:"remember_password"`

	// Profile is the name the command line addresses this connection by
	// (`pgms profile test <name>`), set in the Connect dialog's Profile dialog;
	// empty for a plain recent connection. MaxAllow is the highest operation
	// class the command line may run through it, "" meaning AllowAdmin (see
	// Connection.Ceiling). Both survive a reconnect (addOrUpdate) and exempt the
	// entry from the MaxSavedConnections trim. Absent from connectionAAD:
	// naming a connection must not invalidate its sealed password.
	Profile  string     `json:"profile,omitempty"`
	MaxAllow AllowClass `json:"max_allow,omitempty"`

	// sealed is the on-disk ciphertext Load could not open (replaced key file,
	// hand-edited host/user bound into the AAD, truncated write). Save writes it
	// back verbatim instead of encrypting the "" Password. Unexported, so JSON
	// ignores it.
	sealed string
}

// UnmarshalJSON decodes a connection, a wrongly typed field losing only
// itself: c is assigned before the error is returned, and encoding/json
// carries on with the next connection. A max_allow of the wrong type becomes
// AllowRead rather than "", which would lift the ceiling to AllowAdmin.
func (c *Connection) UnmarshalJSON(data []byte) error {
	type fields Connection // without this method
	var w fields
	err := json.Unmarshal(data, &w)
	if err != nil {
		if !isTypeError(err) {
			return err
		}
		var raw struct {
			MaxAllow any `json:"max_allow"`
		}
		_ = json.Unmarshal(data, &raw) // data parses: only its types are wrong
		if _, isString := raw.MaxAllow.(string); raw.MaxAllow != nil && !isString {
			w.MaxAllow = AllowRead
		}
	}
	*c = Connection(w)
	return err
}

// ConnectionName builds "host,port,database,user", the prefix of a saved
// connection's generated name. Port 0 is spelled DefaultPort.
func ConnectionName(host string, port int, database, user string) string {
	if port == 0 {
		port = DefaultPort
	}
	return host + "," + strconv.Itoa(port) + "," + database + "," + user
}

// GeneratedName is the name AddOrUpdate gives c: ConnectionName, plus the
// service it reads ("db1,5432,app,alice (service prod)"). It is the Connect
// autocomplete label and the dedup key, so it must distinguish any two
// connections: the service is part of it because its entry may supply the
// host, port, database and user the fields leave empty. An SSH profile's adds
// " via user@bastion[:port]", the route that reaches it.
func (c Connection) GeneratedName() string {
	name := ConnectionName(c.Host, c.Port, c.Database, c.User)
	if c.Service != "" {
		name += " (service " + c.Service + ")"
	}
	if c.SSH != nil {
		name += " via " + c.sshEndpoint()
	}
	return name
}

// PasswordUnreadable reports whether Load could not decrypt a stored password
// (the ciphertext is kept). Password alone can't tell "none saved" from
// "unusable": Load blanks both.
func (c *Connection) PasswordUnreadable() bool {
	return c.Password == "" && c.sealed != ""
}

// DisplayName returns a label for the connection.
func (c *Connection) DisplayName() string {
	if c.Name != "" {
		return c.Name
	}
	if c.Host != "" {
		return c.Host
	}
	if c.Service != "" {
		return "service " + c.Service
	}
	return "(unnamed)"
}

// Config is the root configuration structure.
type Config struct {
	// Connections is read freely but changed only through AddOrUpdate and
	// RemoveConnection: Save replays the recorded operations, not this slice.
	Connections []Connection `json:"connections"`
	IconStyle   IconStyle    `json:"icon_style"`
	Theme       ColorTheme   `json:"theme"`
	// TreeStyles is Object Explorer's tree style per color theme; a theme with
	// no entry uses DefaultTreeStyle. Read it through TreeStyleFor.
	TreeStyles    map[ColorTheme]TreeStyle `json:"tree_styles,omitempty"`
	MaxCellLength int                      `json:"max_cell_length"`
	// MaxTextColumnLength is how many characters Results to Text shows per
	// column. Zero or negative means DefaultMaxTextColumnLength.
	MaxTextColumnLength int `json:"max_text_column_length"`
	// IntelliSenseDisabled turns off editor autocomplete. Inverted so the zero
	// value keeps it on.
	IntelliSenseDisabled bool `json:"intellisense_disabled"`
	// MarkUnknownTables underlines table names the IntelliSense cache does not
	// hold. Off by default: a stale cache marks names that exist.
	MarkUnknownTables bool `json:"mark_unknown_tables,omitempty"`
	// IndentWidth is the query editor's indent in spaces. Zero or outside
	// 1..MaxIndentWidth means DefaultIndentWidth.
	IndentWidth int `json:"indent_width"`
	// MaxFetchRows is how many rows a query window keeps per result set in every
	// results mode. Reaching it cancels the rest of the script. Zero means
	// unlimited; Load turns negatives into zero.
	MaxFetchRows int `json:"max_fetch_rows"`
	// ExportKeepFormulas turns off Results To File's and Export Results'
	// formula neutralization (export.RecordWriter.NeutralizeFormulas) for CSV
	// and TSV. Inverted so the zero value keeps the protection on.
	ExportKeepFormulas bool `json:"export_keep_formulas,omitempty"`
	// PictureASCII renders pictures in result cells as ASCII art instead of
	// block sextants (U+1FB00), for a terminal font that lacks those glyphs.
	// The picture panel's Mode switch sets it.
	PictureASCII bool `json:"picture_ascii,omitempty"`
	// ClientToolsDir is the directory pg_dump, pg_restore and pg_dumpall are
	// run from (dump.Find); empty looks on PATH, then in the platform's usual
	// install directories.
	ClientToolsDir string `json:"client_tools_dir,omitempty"`

	// unreadable is Load's error reading an existing config.json; it
	// write-protects this Config (see Save) to spare a likely-intact file.
	unreadable error

	// ops is this process's AddOrUpdate/RemoveConnection calls since the last
	// Save, replayed onto the file as it is now; writing the whole list would
	// delete what another instance saved.
	ops []connOp

	// base is the settings as last loaded or saved, nil for a Config not from
	// Load. Save writes a setting only when it differs from base, else keeps the
	// file's value (another instance may have changed it).
	base *Config

	// readOnly is set by LoadReadOnly: Save refuses.
	readOnly bool

	// sshRecs is ssh_connections.json's records as loaded or saved, with
	// sshOps (this process's changes since, replayed by record id) applied;
	// sshErr why the file could not be loaded, which refuses SSH saves.
	sshRecs []sshRecord
	sshOps  []sshOp
	sshErr  error
	// saving is the SaveJob in flight (BeginSave to EndSave): Reauthorize
	// waits it out, so EndSave cannot adopt a list older than its write.
	saving *SaveJob
}

// connOp is one recorded change to Connections: an AddOrUpdate of add, a
// RemoveConnection of remove, or a SetProfile of profile.
type connOp struct {
	add     *Connection
	remove  string
	profile *profileOp
}

// DefaultMaxCellLength is how many characters a result-grid cell shows before
// truncating; Load applies it to a zero MaxCellLength.
const DefaultMaxCellLength = 24

// DefaultMaxTextColumnLength caps Results to Text columns, so one huge cell
// doesn't pad every row.
const DefaultMaxTextColumnLength = 256

// DefaultIndentWidth and MaxIndentWidth (the clamp ceiling) must agree with
// editor.DefaultIndentWidth / MaxIndentWidth, which config must not import;
// TestIndentWidthDefaultsAgree (internal/tui, once ported) holds them together.
const (
	DefaultIndentWidth = 4
	MaxIndentWidth     = 16
)

// configPath returns the path to the config file.
func configPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, "pgms", "config.json")
}

// OnDiskPath returns where path, a file pgms wrote under the config
// directory, can be found from outside pgms. That is path itself, except in
// a Microsoft Store (MSIX) install: Windows redirects the package's writes
// under %AppData% to
// %LocalAppData%\Packages\<PackageFamilyName>\LocalCache\Roaming, so
// Explorer or an editor opening the %AppData% path finds nothing (or an older
// copy). pgms itself keeps reading and writing the %AppData% path, which
// also lets a Store install read a zip install's existing config through the
// redirection (~/go/gossms/docs/release/windows_store.md § 7). Use it for
// paths shown to the user, never for file I/O.
func OnDiskPath(path string) string {
	roaming, err1 := os.UserConfigDir()
	local, err2 := os.UserCacheDir() // %LocalAppData% on Windows
	if err1 != nil || err2 != nil {
		return path
	}
	return onDiskPath(path, version.PackageFamilyName(), roaming, local)
}

// onDiskPath is OnDiskPath with the package and the two folders injected.
func onDiskPath(path, family, roaming, local string) string {
	if family == "" {
		return path
	}
	rel, err := filepath.Rel(roaming, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return path
	}
	return filepath.Join(local, "Packages", family, "LocalCache", "Roaming", rel)
}

// LogFilePath returns the log file path, beside the config file. Creates the
// directory if missing.
func LogFilePath() (string, error) {
	dir := filepath.Dir(configPath())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return filepath.Join(dir, "pgms.log"), nil
}

// RecoveredDir returns the directory App.EmergencySave writes unsaved query
// text to after a UI-goroutine panic. Created owner-only if missing.
func RecoveredDir() (string, error) {
	dir := filepath.Join(filepath.Dir(configPath()), "recovered")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

// MaxLogSize is the size past which OpenLogFile starts a fresh log.
const MaxLogSize = 5 << 20

// OpenLogFile opens the log for appending (fileutil.OpenLog): owner-only,
// with a file past MaxLogSize first moved to pgms.log.1. Rotation happens only
// at startup, so a session never loses its own lines.
func OpenLogFile() (*os.File, error) {
	path, err := LogFilePath()
	if err != nil {
		return nil, err
	}
	return fileutil.OpenLog(path, MaxLogSize)
}

// Load reads the config, returning an empty one if there is no file. Passwords
// are decrypted (see secret.go); if the key is unavailable or a password won't
// decrypt, that Password is "" and everything else loads.
//
// A file that exists but can't be read comes back unreadable, and Save refuses
// to write it, so a later Save can't overwrite a good file with an empty config.
func Load() *Config {
	path := configPath()
	// A save killed mid-write leaves a temp copy; WriteAtomic's sweep runs only
	// on a later save, which a read-only session never makes.
	fileutil.RemoveStaleTemps(path)
	fileutil.RemoveStaleTemps(filepath.Join(filepath.Dir(path), keyFileName))
	ssh := loadSSH(true)
	if ssh.err != nil {
		log.Printf("config: SSH profiles unavailable: %v", ssh.err)
	}
	data, err := fileutil.ReadFile(path)
	if err != nil {
		cfg := defaultConfig()
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("config: %s exists but could not be read (%v); "+
				"starting with no saved settings and refusing to overwrite it", path, err)
			cfg.unreadable = err
		}
		cfg.base = cfg.settingsSnapshot()
		cfg.setSSH(ssh)
		return cfg
	}
	cfg, err := parseConfig(path, data)
	if err != nil {
		// Not marked unreadable: Save re-reads the file, refusing while it is
		// corrupt and uncopied, saving once repaired.
		log.Printf("config: %v; starting with no saved settings and not saving over it", err)
	}
	cfg.base = cfg.settingsSnapshot()
	defer cfg.setSSH(ssh)

	// Beside an SSH file the key is only read: creating one would orphan
	// its seals. Read as before SSH profiles: the SSH file's policy on it
	// (ssh.keyErr) bears only on SSH profiles.
	var key []byte
	if ssh.present {
		key, err = secret.ReadKey(filepath.Join(filepath.Dir(path), keyFileName))
	} else {
		key, err = loadOrCreateKey(filepath.Dir(path))
	}
	if err != nil {
		log.Printf("config: saved passwords unavailable: %v", err)
		cfg.keepSealed()
		return cfg
	}
	cfg.openPasswords(key, path)
	return cfg
}

// setSSH adopts what loadSSH read and lists its profiles after config.json's.
func (c *Config) setSSH(s sshLoaded) {
	c.sshRecs, c.sshErr = s.recs, s.err
	c.relist(c.Connections)
}

// keepSealed is openPasswords with no key: every ciphertext moves to sealed,
// so Save writes it back instead of encrypting "".
func (c *Config) keepSealed() {
	for i := range c.Connections {
		c.Connections[i].sealed = c.Connections[i].Password
		c.Connections[i].Password = ""
	}
}

// defaultConfig is the Config for a missing file.
func defaultConfig() *Config {
	cfg := new(Config)
	cfg.MaxCellLength = DefaultMaxCellLength
	cfg.MaxTextColumnLength = DefaultMaxTextColumnLength
	cfg.IndentWidth = DefaultIndentWidth
	return cfg
}

// keepCorrupt is fileutil.KeepCorrupt; a variable so tests can make the copy
// fail.
var keepCorrupt = fileutil.KeepCorrupt

// parseConfig decodes config.json's bytes, settings clamped, passwords still
// sealed.
//
// Bytes that don't decode cleanly are kept aside by fileutil.KeepCorrupt: the
// config then starts empty (unparseable) or with the bad values defaulted (a
// wrongly typed field, see decodeConfig), and the next Save rewrites the file
// without the original bytes. The error is non-nil only when that copy failed:
// the bytes then exist nowhere else, and the caller must not write over path.
func parseConfig(path string, data []byte) (*Config, error) {
	cfg, err := decodeConfig(data)
	var keepErr error
	if err != nil {
		if kept, kerr := keepCorrupt(path, data, time.Now()); kerr != nil {
			keepErr = fmt.Errorf("%s did not parse (%v) and could not be kept aside: %w", path, err, kerr)
		} else if isTypeError(err) {
			log.Printf("config: %s has a wrongly typed value (%v); using the default "+
				"for it, the rest loaded; original kept as %s", path, err, kept)
		} else {
			log.Printf("config: %s did not parse (%v); kept as %s", path, err, kept)
		}
	}
	return cfg, keepErr
}

// isTypeError reports whether a config decode error is only a wrongly typed
// value: encoding/json then skips that value and decodes everything else.
func isTypeError(err error) bool {
	_, ok := errors.AsType[*json.UnmarshalTypeError](err)
	return ok
}

// decodeConfig is parseConfig without the corrupt-file copy, returning the
// decode error. Bytes that do not parse give an empty, clamped Config.
//
// A wrongly typed value (an older or newer build, a hand edit) is not a parse
// failure: encoding/json zeroes just that value and decodes the rest, and the
// partial Config is kept, its settings clamped below. Discarding it made one
// bad setting hide every saved connection, and the next Save wrote the file
// back without them (gossms 362b839).
func decodeConfig(data []byte) (*Config, error) {
	cfg := new(Config)
	err := json.Unmarshal(data, cfg)
	if err != nil && !isTypeError(err) {
		cfg = new(Config)
	}
	if cfg.MaxCellLength <= 0 {
		cfg.MaxCellLength = DefaultMaxCellLength
	}
	if cfg.MaxTextColumnLength <= 0 {
		cfg.MaxTextColumnLength = DefaultMaxTextColumnLength
	}
	if cfg.IndentWidth < 1 || cfg.IndentWidth > MaxIndentWidth {
		cfg.IndentWidth = DefaultIndentWidth
	}
	cfg.MaxFetchRows = max(cfg.MaxFetchRows, 0)
	return cfg, err
}

// openPasswords decrypts every connection's password in place. One that won't
// open keeps its ciphertext in sealed, so Save writes it back unchanged.
func (c *Config) openPasswords(key []byte, path string) {
	failed := 0
	for i := range c.Connections {
		stored := c.Connections[i].Password
		plain, ok := decryptPassword(key, c.Connections[i])
		if !ok {
			c.Connections[i].sealed = stored
			failed++
		}
		c.Connections[i].Password = plain
	}
	if failed > 0 {
		log.Printf("config: %d saved password(s) could not be decrypted and are "+
			"preserved as-is in %s; re-enter the password to replace one", failed, path)
	}
}

// settingsSnapshot deep-copies c without its connections or bookkeeping, for
// base. Whole-struct, so new settings are covered unlisted; deep, because a
// map or slice shared with c would see in-place writes, compare equal in
// mergeSettings, and the setting would silently not be saved.
func (c *Config) settingsSnapshot() *Config {
	snap := *c
	snap.Connections, snap.ops, snap.base, snap.unreadable = nil, nil, nil, nil
	snap.sshRecs, snap.sshOps, snap.sshErr, snap.saving = nil, nil, nil, nil
	snap.readOnly = false
	sv := reflect.ValueOf(&snap).Elem()
	for i := range sv.NumField() {
		if f := sv.Field(i); f.CanSet() {
			f.Set(deepCopy(f))
		}
	}
	return &snap
}

// deepCopy returns a copy of v sharing no map, slice or pointer with it,
// through exported struct fields (unexported ones are copied as they are).
func deepCopy(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.Map:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		for it := v.MapRange(); it.Next(); {
			out.SetMapIndex(deepCopy(it.Key()), deepCopy(it.Value()))
		}
		return out
	case reflect.Slice:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := range v.Len() {
			out.Index(i).Set(deepCopy(v.Index(i)))
		}
		return out
	case reflect.Pointer:
		if v.IsNil() {
			return v
		}
		out := reflect.New(v.Type().Elem())
		out.Elem().Set(deepCopy(v.Elem()))
		return out
	case reflect.Interface:
		if v.IsNil() {
			return v
		}
		out := reflect.New(v.Type()).Elem()
		out.Set(deepCopy(v.Elem()))
		return out
	case reflect.Struct, reflect.Array:
		out := reflect.New(v.Type()).Elem()
		out.Set(v)
		if v.Kind() == reflect.Array {
			for i := range v.Len() {
				out.Index(i).Set(deepCopy(v.Index(i)))
			}
			return out
		}
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				out.Field(i).Set(deepCopy(v.Field(i)))
			}
		}
		return out
	}
	return v
}

// mergeSettings copies into dst every setting cur changed since base (all
// exported fields but Connections), by reflection like settingsSnapshot. A map
// merges entry by entry (gossms 8a3071a).
func mergeSettings(cur, base, dst *Config) {
	if base == nil {
		base = new(Config)
	}
	cv, bv, dv := reflect.ValueOf(cur).Elem(), reflect.ValueOf(base).Elem(), reflect.ValueOf(dst).Elem()
	t := cv.Type()
	for i := range t.NumField() {
		if f := t.Field(i); !f.IsExported() || f.Name == "Connections" {
			continue
		}
		c, b, d := cv.Field(i), bv.Field(i), dv.Field(i)
		if reflect.DeepEqual(c.Interface(), b.Interface()) {
			continue
		}
		if c.Kind() != reflect.Map {
			d.Set(deepCopy(c))
			continue
		}
		// Only our edits and deletions win, not an unrelated entry still in
		// our stale snapshot.
		merged := deepCopy(d)
		for _, key := range b.MapKeys() {
			if !c.MapIndex(key).IsValid() && !merged.IsNil() {
				merged.SetMapIndex(key, reflect.Value{})
			}
		}
		for _, key := range c.MapKeys() {
			value, before := c.MapIndex(key), b.MapIndex(key)
			if before.IsValid() && reflect.DeepEqual(value.Interface(), before.Interface()) {
				continue
			}
			if merged.IsNil() {
				merged = reflect.MakeMap(c.Type())
			}
			merged.SetMapIndex(key, deepCopy(value))
		}
		d.Set(merged)
	}
}

// MaxSavedConnections caps saved recent connections. Named ones (Profile set)
// are not counted or trimmed.
const MaxSavedConnections = 30

// AddOrUpdate saves a successful connection. Name is set to
// conn.GeneratedName(), the dedup key: a match is replaced, and its Profile and
// MaxAllow carry over. The entry moves to the end (most recent) and the oldest
// unnamed entries are trimmed to MaxSavedConnections. Runtime-only authentication
// methods are ignored without touching history or the original saved profile.
// An SSH profile only records the reconnect (TouchSSH): config.json is never
// touched for it.
func (c *Config) AddOrUpdate(conn Connection) {
	if conn.AuthMethod != AuthPassword {
		return
	}
	if conn.SSH != nil {
		c.TouchSSH(conn.RecordID)
		return
	}
	conn.Name = conn.GeneratedName()
	// Remember Password off: the entry is saved without a password, and the
	// replaced entry's ciphertext goes with it.
	if !conn.RememberPassword {
		conn.Password = ""
	}
	c.relist(addOrUpdate(c.direct(), conn))
	c.ops = append(c.ops, connOp{add: &conn})
}

// addOrUpdate is AddOrUpdate on a list, for Save to replay onto the file's.
// The carry-over happens here so a replayed op takes the profile the file holds
// then, which another instance may have changed.
func addOrUpdate(list []Connection, conn Connection) []Connection {
	if conn.Profile == "" {
		if i := slices.IndexFunc(list, func(e Connection) bool {
			return e.Profile != "" && keyMatches(e, conn.Name)
		}); i >= 0 {
			conn.Profile, conn.MaxAllow = list[i].Profile, list[i].MaxAllow
		}
	}
	list, _ = removeConnection(list, conn.Name)
	list = append(list, conn)
	return trimUnnamed(list)
}

// trimUnnamed drops the oldest unnamed entries past MaxSavedConnections;
// named ones stay wherever they are.
func trimUnnamed(list []Connection) []Connection {
	excess := -MaxSavedConnections
	for _, e := range list {
		if e.Profile == "" {
			excess++
		}
	}
	if excess <= 0 {
		return list
	}
	return slices.DeleteFunc(list, func(e Connection) bool {
		if e.Profile != "" || excess == 0 {
			return false
		}
		excess--
		return true
	})
}

// RemoveConnection deletes the saved connection named name (and its sealed
// password), reporting whether one was found. The generated name is matched
// too, so a hand-edited Name does not hide an entry. Only the SSH profile
// ProfileByName would pick by that name is deleted, from its own file; a name
// both files hold deletes nothing (ErrProfileAmbiguous).
func (c *Config) RemoveConnection(name string) bool {
	i, err := c.pick(name)
	if err != nil {
		return false
	}
	if c.Connections[i].SSH != nil {
		return c.DeleteSSHEntry(c.Connections[i])
	}
	direct, _ := removeConnection(c.direct(), name)
	c.relist(direct)
	c.ops = append(c.ops, connOp{remove: name})
	return true
}

// removeConnection is RemoveConnection on a list. Every match goes: a
// hand-edited config can hold distinct names generating the same name.
func removeConnection(list []Connection, name string) ([]Connection, bool) {
	n := len(list)
	list = slices.DeleteFunc(list, func(existing Connection) bool {
		return keyMatches(existing, name)
	})
	return list, len(list) != n
}

// MatchByHost returns saved connections whose Host has the given
// case-insensitive prefix, most recent first (empty prefix: all).
func (c *Config) MatchByHost(prefix string) []Connection {
	prefix = strings.ToLower(prefix)
	var out []Connection
	for _, conn := range slices.Backward(c.Connections) {
		if strings.HasPrefix(strings.ToLower(conn.Host), prefix) {
			out = append(out, conn)
		}
	}
	return out
}
