// Package cmd holds the command line's command handlers, one file per command
// group. A handler turns config, pgmo or query results into an
// output.Result; it formats nothing and chooses no exit code beyond the
// *output.Error it returns.
//
// Ported from gossms internal/cli/cmd (7fbc13e): agent context, the profile
// group, the query and plan groups, and the server group's info and config
// list/get. The other groups are pgms's later work (docs/open-threads.md).
package cmd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/radix29/pgmo"

	"github.com/radix29/pgms/internal/cli/connect"
	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/spec"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/maintenance"
)

// Deps is what the handlers reach the outside world through, so tests run
// them without a config directory or a server.
type Deps struct {
	// LoadConfig reads the saved connections (config.LoadReadOnly).
	LoadConfig func() (*config.Config, error)
	// Connect dials (db.Connect).
	Connect connect.ConnectFunc
	// OpenSession opens the one query session a query command runs its
	// script on (OpenQuerySession).
	OpenSession func(ctx context.Context, sc *db.ServerConn, database string) (Session, error)
	// Maintain runs a maint command's statement (RunMaintenance).
	Maintain func(ctx context.Context, srv *pgmo.Server, op maintenance.Op) (maintenance.Result, error)
	// Tools runs pg_dump, pg_restore and pg_dumpall (ClientTools).
	Tools DumpTools
}

// ProfileCommands is the profile group: its node and its commands.
func ProfileCommands(d Deps) []*spec.Command {
	return []*spec.Command{
		{
			Path:    []string{"profile"},
			Summary: "List, show and test saved connection profiles",
			Description: "A profile is a saved connection named in the TUI: select it under Recent Connections in the Connect dialog " +
				"and choose Profile.... The command line only reads profiles; it never writes the configuration.",
			Class: spec.ClassRead,
		},
		{
			Path:    []string{"profile", "list"},
			Summary: "List the saved profiles: host, database, role, service, ceiling, saved password",
			Description: "Lists the named profiles, sorted by name. --all adds the unnamed recent connections, most recent first, " +
				"named by their generated name, which --profile also accepts. Passwords are never shown, only whether one is saved.",
			Options: []spec.Option{
				{Name: "all", Type: spec.TypeBool, Help: "Also list unnamed recent connections"},
			},
			Class: spec.ClassRead,
			Run:   d.profileList,
			Examples: []string{
				"pgms profile list",
				"pgms profile list --all -o json",
			},
		},
		{
			Path:    []string{"profile", "show"},
			Summary: "Show one profile's settings, its operation ceiling and whether its saved password opens",
			Args:    []spec.Arg{{Name: "name", Help: "Profile name, or a recent connection's generated name", Required: true}},
			Class:   spec.ClassRead,
			Run:     d.profileShow,
			Examples: []string{
				"pgms profile show dev",
				"pgms profile show dev -o json",
			},
		},
		{
			Path:    []string{"profile", "test"},
			Summary: "Connect through a profile and report the server version, role, password source and latency",
			Description: "Connects as every command will: the profile, with any connection option given here laid over it, " +
				"and libpq's chain (service file, PG* variables, password file) for what both leave empty. " +
				"An option that changes the host, port, role or service, or weakens TLS, does not send the profile's " +
				"saved password; pass --password-env or --password-stdin then.",
			Args:    []spec.Arg{{Name: "name", Help: "Profile name, or a recent connection's generated name", Required: true}},
			Options: connect.Options(),
			Class:   spec.ClassRead,
			Run:     d.profileTest,
			Examples: []string{
				"pgms profile test dev",
				"pgms profile test dev --database postgres -o json",
			},
		},
	}
}

func (d Deps) load() (*config.Config, error) {
	cfg, err := d.LoadConfig()
	if err != nil {
		return nil, output.NewError(output.CodeGeneralError, err.Error(),
			"The TUI repairs an unparseable configuration on its next start (it keeps a copy aside).")
	}
	return cfg, nil
}

// loaded is load's answer for what another reader (config.LoadMetadata)
// returned.
func loaded(cfg *config.Config, err error) (*config.Config, error) {
	return Deps{LoadConfig: func() (*config.Config, error) { return cfg, err }}.load()
}

// profileConfig is name's profile and the configuration it was read from:
// first by its metadata alone (config.LoadMetadata), so an SSH profile opens
// no direct profile's seal; a direct one is then read as before
// (LoadConfig), as is a name the metadata lacks.
func (d Deps) profileConfig(name string) (*config.Config, config.Connection, error) {
	meta, err := loaded(config.LoadMetadata())
	if err != nil {
		return nil, config.Connection{}, err
	}
	c, err := connect.Lookup(meta, name)
	if e, ok := errors.AsType[*output.Error](err); err != nil && (!ok || e.Code != output.CodeNotFound) {
		return nil, c, err
	}
	if c.SSH != nil {
		return meta, c, nil
	}
	cfg, err := d.load()
	if err != nil {
		return nil, config.Connection{}, err
	}
	c, err = connect.Lookup(cfg, name)
	return cfg, c, err
}

// passwordState is a saved connection's password as profile list/show report
// it: never the password, only whether there is one the command line can use.
func passwordState(c config.Connection) string {
	switch {
	case c.PasswordUnreadable():
		return "unreadable"
	case c.Password != "":
		return "saved"
	default:
		return "none"
	}
}

func ptr(s string) *string { return &s }

// orNull is s, or NULL when it is empty.
func orNull(s string) *string {
	if s == "" {
		return nil
	}
	return ptr(s)
}

func portCell(p int) *string {
	if p == 0 {
		return nil
	}
	return ptr(strconv.Itoa(p))
}

func (d Deps) profileList(_ context.Context, inv *spec.Invocation) (*output.Result, error) {
	cfg, err := d.load()
	if err != nil {
		return nil, err
	}
	set := output.Set{Columns: []output.Column{
		{Name: "name"}, {Name: "kind"}, {Name: "host", Nullable: true}, {Name: "port", Type: "int4", Nullable: true},
		{Name: "database", Nullable: true}, {Name: "user", Nullable: true}, {Name: "service", Nullable: true},
		{Name: "max_allow", Nullable: true}, {Name: "password"},
	}}
	// SSH profiles come from their metadata alone; a saved password is
	// reported from its seal, which stays shut.
	var ssh []config.Connection
	var meta *config.Config
	if meta, err = loaded(config.LoadMetadata()); err != nil {
		return nil, err
	}
	for _, c := range meta.Connections {
		if c.SSH != nil {
			ssh = append(ssh, c)
		}
	}
	row := func(name, kind string, c config.Connection, maxAllow *string) []*string {
		pw := passwordState(c)
		if c.SSH != nil {
			seals, _ := meta.SSHSealsOf(c.RecordID)
			pw = savedState(seals.Password)
		}
		return []*string{ptr(name), ptr(kind), orNull(c.Host), portCell(c.Port), orNull(c.Database),
			orNull(c.User), orNull(c.Service), maxAllow, ptr(pw)}
	}
	profiles := cfg.Profiles()
	for _, c := range ssh {
		if c.Profile != "" {
			profiles = append(profiles, c)
		}
	}
	slices.SortStableFunc(profiles, func(a, b config.Connection) int {
		return strings.Compare(strings.ToLower(a.Profile), strings.ToLower(b.Profile))
	})
	for _, c := range profiles {
		set.Rows = append(set.Rows, row(c.Profile, "profile", c, ptr(string(c.Ceiling()))))
	}
	if inv.Values["all"].(bool) {
		for _, c := range append(cfg.MatchByHost(""), ssh...) {
			if c.Profile == "" {
				set.Rows = append(set.Rows, row(c.GeneratedName(), "recent", c, nil))
			}
		}
	}
	set.TotalRowCount = len(set.Rows)
	res := &output.Result{Sets: []output.Set{set}}
	res.Warnings = append(res.Warnings, sshWarnings(meta)...)
	if len(set.Rows) == 0 {
		res.Messages = append(res.Messages, output.Message{Type: "info", Text: noProfiles(meta)})
	}
	return res, nil
}

// sshWarnings is the warning for meta's unloadable SSH file, if any.
func sshWarnings(meta *config.Config) []string {
	if meta == nil || meta.SSHError() == nil {
		return nil
	}
	return []string{connect.SSHFileError(meta.SSHError()).Message}
}

// noProfiles says how to make one, since an empty list is the first thing a
// new user meets.
func noProfiles(cfg *config.Config) string {
	if len(cfg.Connections) > 0 {
		return fmt.Sprintf("No profiles yet; %d recent connection(s) can be named in the TUI (Connect dialog, Profile...), "+
			"or used by their generated name: `pgms profile list --all`.", len(cfg.Connections))
	}
	return "No saved connections. Connect once in the TUI, then name the connection there (Connect dialog, Profile...); " +
		"or connect ad hoc with --server or --service."
}

func (d Deps) profileShow(_ context.Context, inv *spec.Invocation) (*output.Result, error) {
	cfg, c, err := d.profileConfig(inv.Args[0])
	if err != nil {
		return nil, err
	}
	kind, name, maxAllow := "recent", c.GeneratedName(), ""
	if c.Profile != "" {
		kind, name, maxAllow = "profile", c.Profile, string(c.Ceiling())
	}
	if c.SSH != nil {
		return sshProfileShow(cfg, c, kind, maxAllow), nil
	}
	port := ""
	if c.Port != 0 {
		port = strconv.Itoa(c.Port)
	}
	res := &output.Result{Fields: []output.Field{
		{Key: "name", Value: name},
		{Key: "kind", Value: kind},
		{Key: "generatedName", Value: c.GeneratedName()},
		{Key: "host", Value: c.Host},
		{Key: "port", Value: port},
		{Key: "database", Value: c.Database},
		{Key: "user", Value: c.User},
		{Key: "service", Value: c.Service},
		{Key: "sslmode", Value: string(c.SSLMode)},
		{Key: "sslrootcert", Value: c.SSLRootCert},
		{Key: "extraProperties", Value: extraKeys(c.ExtraProperties)},
		{Key: "maxAllow", Value: maxAllow},
		{Key: "password", Value: passwordState(c)},
	}}
	if c.PasswordUnreadable() {
		res.Warnings = append(res.Warnings, fmt.Sprintf(
			"The saved password cannot be opened (the key file in %s is missing or replaced, or the entry was edited by hand); "+
				"reconnect in the TUI with Remember Password ticked to save it again.", config.OnDiskPath(config.ConfigDir())))
	}
	return res, nil
}

// savedState is whether seal holds a saved secret.
func savedState(seal string) string { return map[bool]string{true: "saved", false: "none"}[seal != ""] }

// sshProfileShow is profile show for c, an SSH profile, from its metadata
// alone: named by connect.SSHDisplay, no generated name (it carries the
// users), its passwords only as whether a seal is saved.
func sshProfileShow(cfg *config.Config, c config.Connection, kind, maxAllow string) *output.Result {
	seals, _ := cfg.SSHSealsOf(c.RecordID)
	return &output.Result{Fields: []output.Field{
		{Key: "name", Value: connect.SSHDisplay(c)},
		{Key: "kind", Value: kind},
		{Key: "host", Value: c.Host},
		{Key: "port", Value: strconv.Itoa(c.Port)},
		{Key: "database", Value: c.Database},
		{Key: "user", Value: c.User},
		{Key: "sslmode", Value: string(c.SSLMode)},
		{Key: "sslrootcert", Value: c.SSLRootCert},
		{Key: "extraProperties", Value: extraKeys(c.ExtraProperties)},
		{Key: "sshHost", Value: c.SSH.Host},
		{Key: "sshPort", Value: strconv.Itoa(c.SSH.Port)},
		{Key: "sshUser", Value: c.SSH.User},
		{Key: "sshAuth", Value: string(c.SSH.Auth)},
		{Key: "maxAllow", Value: maxAllow},
		{Key: "password", Value: savedState(seals.Password)},
		{Key: "sshSecret", Value: savedState(seals.SSHSecret)},
	}}
}

// extraKeys is the Custom Properties' keys only: a value may be anything the
// user put there, and profile show never prints what could be a secret.
func extraKeys(extra string) string {
	props, err := db.ParseExtraProperties(extra)
	if err != nil {
		return "(unparseable)"
	}
	var keys []string
	for k := range props {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return strings.Join(keys, ", ")
}

func (d Deps) profileTest(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	cfg, _, err := d.profileConfig(inv.Args[0])
	if err != nil {
		return nil, err
	}
	t, err := connect.Resolve(inv, cfg, inv.Args[0])
	if err != nil {
		return nil, err
	}
	res := &output.Result{Server: connect.Address(t.Conn), Database: t.Conn.Database}
	start := time.Now()
	sc, err := connect.Open(ctx, t, d.Connect)
	if err != nil {
		return res, err
	}
	defer sc.Close()
	latency := time.Since(start)
	if t.Conn.SSH != nil && t.Password == "none" {
		if src := sc.SSHPasswordSource(); src != "" {
			t.Password = src
		}
	}
	srv := sc.Server
	res.Server, res.Database = sc.Address(), srv.CurrentDatabase()
	res.Fields = []output.Field{
		{Key: "profile", Value: t.Profile},
		{Key: "address", Value: sc.Address()},
		{Key: "serverVersion", Value: srv.Version().String()},
		{Key: "role", Value: sc.User()},
		{Key: "connectedDatabase", Value: srv.CurrentDatabase()},
		{Key: "passwordSource", Value: t.Password},
		{Key: "maxAllow", Value: string(t.Ceiling)},
		{Key: "latencyMs", Value: strconv.FormatInt(latency.Milliseconds(), 10)},
	}
	if info, err := srv.Info(ctx); err == nil {
		res.Fields = slices.Insert(res.Fields, 3,
			output.Field{Key: "inRecovery", Value: strconv.FormatBool(info.InRecovery)},
			output.Field{Key: "managedService", Value: string(info.Managed)})
	} else {
		res.Warnings = append(res.Warnings, "The server's details could not be read: "+err.Error())
	}
	if t.SavedPasswordDropped {
		res.Warnings = append(res.Warnings,
			"The profile's saved password was not sent: an override changed the host, port, role, service or TLS.")
	}
	return res, nil
}
