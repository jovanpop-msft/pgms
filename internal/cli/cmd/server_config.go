package cmd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/spec"
	"github.com/radix29/pgms/internal/sqltext"
)

// server config's own options. set and reset are in server_config_write.go.
const (
	optName           = "name"
	optCategory       = "category"
	optNonDefault     = "non-default"
	optPendingRestart = "pending-restart"
)

// maxConfigMatches bounds the names an unknown parameter's hint suggests, as
// in gossms.
const maxConfigMatches = 3

// configValueText is what server config list and get say about the values,
// in their descriptions.
const configValueText = "value is the value in this session, in unit (shared_buffers reads 16384 with unit 8kB), " +
	"and source says where it came from (default, configuration file, command line, database, user, client, " +
	"session…): a value the database, the role or the connection set shows as that one. default is the " +
	"built-in default (boot_val), min and max an integer or real parameter's range, context when a change " +
	"takes effect (internal: never; postmaster: at a restart; sighup: at a reload; backend: for new " +
	"sessions; superuser and user: a session may SET it), and pending_restart that the configuration files " +
	"hold a value that waits for a restart. A superuser-only parameter (the file locations, log_directory " +
	"and others) is hidden from a role that is neither a superuser nor a member of " + readAllSettings +
	": a warning says so."

func serverConfigCommands(d Deps) []*spec.Command {
	return append([]*spec.Command{
		{
			Path:    []string{"server", "config"},
			Summary: "List, show and change the configuration parameters (pg_settings, ALTER SYSTEM)",
			Class:   spec.ClassRead,
		},
		{
			Path:    []string{"server", "config", "list"},
			Summary: "List the configuration parameters: value, unit, default, source, context, range",
			Description: "One row per pg_settings parameter the role may see, by name. " + configValueText +
				" --name keeps the names containing the text and --category the categories containing it " +
				"(ASCII letters ignoring case, as the server compares names), --non-default those whose value " +
				"came from somewhere other than the built-in default, the server's own override or the " +
				"connection (source not default, override or client), --pending-restart those waiting for a " +
				"restart.",
			Options: append(ConnectOptions(),
				spec.Option{Name: optName, Type: spec.TypeString, Help: "Only names containing this text"},
				spec.Option{Name: optCategory, Type: spec.TypeString, Help: "Only categories containing this text (\"Memory\", \"WAL\")"},
				spec.Option{Name: optNonDefault, Type: spec.TypeBool, Help: "Only parameters set by a file, the command line, a database, a role or a session"},
				spec.Option{Name: optPendingRestart, Type: spec.TypeBool, Help: "Only parameters whose new value waits for a restart"},
			),
			Class: spec.ClassRead,
			Run:   d.serverConfigList,
			Examples: []string{
				"pgms server config list -p dev --non-default",
				"pgms server config list -p dev --category memory -o json",
				"pgms server config list -p dev --name wal",
			},
		},
		{
			Path:    []string{"server", "config", "get"},
			Summary: "Show parameters by name, with their description, allowed values and the line that set them",
			Description: "The list's row for each parameter named, in the order given, and what judging it takes: " +
				"reset_value (what RESET returns the session to), allowed (on, off; an enum's values; an " +
				"integer's or real's range with its unit), description, source_file and source_line (the line " +
				"that set it, when source is configuration file and the role may see it: a superuser or " +
				readAllSettings + "), and can_alter_system (the role may change it with ALTER SYSTEM: a " +
				"superuser, or a role granted ALTER SYSTEM on it). A name matches as the server matches one, " +
				"ASCII letters ignoring case (timezone is TimeZone); an unknown one is exit 8 naming up to 3 " +
				"that contain it. " + configValueText,
			Args:    []spec.Arg{{Name: "name", Help: "A parameter's name (shared_buffers, TimeZone, pg_stat_statements.max)", Required: true, Repeat: true}},
			Options: ConnectOptions(),
			Class:   spec.ClassRead,
			Run:     d.serverConfigGet,
			Examples: []string{
				"pgms server config get shared_buffers -p dev",
				"pgms server config get work_mem maintenance_work_mem -p dev -o json",
			},
		},
	}, serverConfigWriteCommands(d)...)
}

// containsFolded reports whether s contains sub, A–Z folded and nothing else,
// as the server compares parameter names (guc_name_compare).
func containsFolded(s, sub string) bool {
	return strings.Contains(sqltext.LowerASCII(s), sqltext.LowerASCII(sub))
}

// hiddenSettingsWarning is the warning for a role that pg_settings hides the
// superuser-only parameters from; "" when the role sees them, or when its
// capabilities could not be read (not known to be hidden).
func hiddenSettingsWarning(ctx context.Context, srv *pgmo.Server) string {
	caps, err := srv.Capabilities(ctx)
	if err != nil || !caps.Probed() || caps.InRole(readAllSettings) {
		return ""
	}
	return "Superuser-only parameters (the file locations, log_directory and others) are hidden: they need a " +
		"superuser or a member of " + readAllSettings + "."
}

// --- server config list -----------------------------------------------------

// connectionSources are the sources --non-default leaves out besides the
// built-in default: the server's own computed value (override), and the
// value the connection itself asked for (client: application_name,
// client_encoding), which is the caller's, not the server's configuration.
var connectionSources = []string{"default", "override", "client"}

func (d Deps) serverConfigList(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	res := &output.Result{}
	sc, err := d.connectServer(ctx, inv, res)
	if err != nil {
		return res, err
	}
	defer sc.Close()

	settings, err := sc.Server.Settings(ctx, pgmo.ObjectFilter{})
	if err != nil {
		return res, readError(err)
	}
	name, category := inv.Values[optName].(string), inv.Values[optCategory].(string)
	nonDefault, pending := inv.Values[optNonDefault].(bool), inv.Values[optPendingRestart].(bool)
	settings = slices.DeleteFunc(settings, func(st *pgmo.Setting) bool {
		return !containsFolded(st.Name, name) || !containsFolded(st.Category, category) ||
			nonDefault && slices.Contains(connectionSources, st.Source) || pending && !st.PendingRestart
	})
	if w := hiddenSettingsWarning(ctx, sc.Server); w != "" {
		res.Warnings = append(res.Warnings, w)
	}
	res.Sets = []output.Set{settingSet(settings, false)}
	return res, nil
}

// settingSet is settings as server config list's result set; detail adds
// server config get's columns.
func settingSet(settings []*pgmo.Setting, detail bool) output.Set {
	text := func(name string, nullable bool) output.Column {
		return output.Column{Name: name, Type: "text", Nullable: nullable}
	}
	set := output.Set{Columns: []output.Column{
		text("name", false), text("value", false), text("unit", true), text("default", false),
		text("source", false), text("context", false), text("type", false),
		text("min", true), text("max", true), {Name: "pending_restart", Type: "bool"}, text("category", false),
	}}
	if detail {
		set.Columns = append(set.Columns,
			text("reset_value", false), text("allowed", true), text("description", false),
			text("source_file", true), output.Column{Name: "source_line", Type: "int4", Nullable: true},
			output.Column{Name: "can_alter_system", Type: "bool"})
	}
	for _, st := range settings {
		row := []*string{ptr(st.Name), ptr(st.Value), orNull(st.Unit), ptr(st.BootValue),
			ptr(st.Source), ptr(string(st.Context)), ptr(string(st.Type)),
			orNull(st.Min), orNull(st.Max), boolCell(st.PendingRestart), ptr(st.Category)}
		if detail {
			var line *string
			if st.SourceFile != "" {
				line = ptr(strconv.Itoa(st.SourceLine))
			}
			row = append(row, ptr(st.ResetValue), orNull(st.AllowedValues()), ptr(st.Description),
				orNull(st.SourceFile), line, boolCell(st.CanAlterSystem))
		}
		set.Rows = append(set.Rows, row)
	}
	set.TotalRowCount = len(set.Rows)
	return set
}

// --- server config get ------------------------------------------------------

func (d Deps) serverConfigGet(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	res := &output.Result{}
	sc, err := d.connectServer(ctx, inv, res)
	if err != nil {
		return res, err
	}
	defer sc.Close()

	var rows []*pgmo.Setting
	for _, name := range inv.Args {
		st, err := sc.Server.SettingByName(ctx, name)
		if errors.Is(err, pgmo.ErrNotFound) {
			return res, unknownSetting(ctx, sc.Server, name)
		}
		if err != nil {
			return res, readError(err)
		}
		if !slices.ContainsFunc(rows, func(r *pgmo.Setting) bool { return r.Name == st.Name }) {
			rows = append(rows, st)
		}
	}
	res.Sets = []output.Set{settingSet(rows, true)}
	return res, nil
}

// unknownSetting is NOT_FOUND for name, its hint naming up to
// maxConfigMatches parameters that contain it, and saying so when the role
// is one pg_settings hides the superuser-only parameters from.
func unknownSetting(ctx context.Context, srv *pgmo.Server, name string) *output.Error {
	var matches []string
	if all, err := srv.Settings(ctx, pgmo.ObjectFilter{}); err == nil {
		for _, st := range all {
			if len(matches) == maxConfigMatches {
				break
			}
			if containsFolded(st.Name, name) {
				matches = append(matches, st.Name)
			}
		}
	}
	hint := "Run `pgms server config list --name <text>` to find the parameter's name."
	if len(matches) > 0 {
		hint = "Did you mean " + strings.Join(matches, ", ") + "?"
	}
	if hiddenSettingsWarning(ctx, srv) != "" {
		hint += " A superuser-only parameter is hidden from this role: it needs a superuser or a member of " +
			readAllSettings + "."
	}
	return output.NewError(output.CodeNotFound, fmt.Sprintf("no server parameter %q", name), hint)
}
