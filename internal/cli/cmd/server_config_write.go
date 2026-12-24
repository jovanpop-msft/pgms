package cmd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"

	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/spec"
)

// server config set and reset: gossms's, over ALTER SYSTEM and a reload, as
// Server Properties' Settings page applies its edits. Neither takes
// --confirm: each is undone by the other. gossms's --accept-risk blocks
// memory and CPU figures of SQL Server's options and is not ported (the
// server checks every value's type and range itself), nor its --override.

// configReloadWait is how long set and reset wait for the reload to take
// effect before reading back: the Settings page waits as long.
const configReloadWait = 2 * time.Second

// preloadLibraries is the one parameter whose bad value the server accepts
// and then fails to start on.
const preloadLibraries = "shared_preload_libraries"

// sourceCommandLine is pg_settings' source of a parameter given on the
// server's command line (postgres -c, pg_ctl -o), as Patroni starts it.
const sourceCommandLine = "command line"

// commandLineWarning is the warning for a parameter whose source is
// sourceCommandLine: that value wins over the configuration files, at a
// reload and at a restart alike.
func commandLineWarning(name string) string {
	return name + " is set on the server's command line, which wins over the configuration files: the change has " +
		"no effect, not even after a restart, until the server is started without it."
}

const configWriteText = "Needs --allow admin, and a superuser or ALTER SYSTEM granted on each parameter (server " +
	"config get's can_alter_system); the reload needs a superuser or EXECUTE on pg_reload_conf, and without it the values are written and wait for one, " +
	"with a warning. Each parameter is " +
	"read first: an unknown name is exit 8, a read-only one (context internal) exit 11, one the role may not " +
	"change exit 9, and nothing is sent. Then one ALTER SYSTEM per parameter, which rewrites " +
	"postgresql.auto.conf, and pg_reload_conf, which applies every changed line of the configuration files, " +
	"others' edits too. ALTER SYSTEM cannot run in a transaction: a value the server refuses stops the command " +
	"(exit 5) with the earlier parameters written and reloaded, as the change set shows. The change set holds " +
	"before, requested, after (this session's value, read back), unit, source, context and pending_restart. " +
	"--dry-run prints the statements and a planned_change set without running them. Warnings: a value the server's " +
	"command line overrides, one that waits for a restart, one only new sessions take, one this session does not " +
	"show because its database, role or connection sets its own, and a reload not seen within 2 s."

func serverConfigWriteCommands(d Deps) []*spec.Command {
	options := func() []spec.Option { return slices.Concat(ConnectOptions(), writeOptions()) }
	return []*spec.Command{
		{
			Path:    []string{"server", "config", "set"},
			Summary: "Write parameters with ALTER SYSTEM SET and reload the configuration",
			Description: "Takes name value pairs; a name is as for server config get, and a value starting with " +
				"-- follows --. A value is written as the server reads it (64MB, 5min, on). A list parameter " +
				"(search_path, shared_preload_libraries) takes its elements comma-separated in one value. A name " +
				"with no value or given twice is exit 2. " + configWriteText,
			Args: []spec.Arg{
				{Name: "name", Help: "A parameter's name", Required: true},
				{Name: "value", Help: "Its new value; further name value pairs may follow", Required: true, Repeat: true},
			},
			Options: options(),
			Class:   spec.ClassAdmin,
			Run:     d.serverConfigSet,
			Examples: []string{
				"pgms server config set work_mem 64MB -p dev --allow admin --dry-run",
				"pgms server config set log_min_duration_statement 500ms log_lock_waits on -p dev --allow admin",
			},
		},
		{
			Path:    []string{"server", "config", "reset"},
			Summary: "Remove parameters from postgresql.auto.conf (ALTER SYSTEM RESET) and reload",
			Description: "postgresql.conf's value, or the built-in one, then applies; one postgresql.auto.conf " +
				"does not set is left as it is. A parameter already waiting for a restart stays pending until it. " +
				"There is no RESET ALL: it would drop what others wrote. " + configWriteText,
			Args:    []spec.Arg{{Name: "name", Help: "A parameter's name", Required: true, Repeat: true}},
			Options: options(),
			Class:   spec.ClassAdmin,
			Run:     d.serverConfigReset,
			Examples: []string{
				"pgms server config reset work_mem -p dev --allow admin --dry-run",
			},
		},
	}
}

func (d Deps) serverConfigSet(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	if len(inv.Args)%2 != 0 {
		return nil, usageError(fmt.Sprintf("%q has no value", inv.Args[len(inv.Args)-1]),
			"Give name value pairs: pgms server config set work_mem 64MB log_lock_waits on.")
	}
	return d.applyConfig(ctx, inv, false)
}

func (d Deps) serverConfigReset(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	return d.applyConfig(ctx, inv, true)
}

// configChange is one parameter set or reset changes: its row in the first
// read, and the value asked for, unused by reset.
type configChange struct {
	st    *pgmo.Setting
	value string
}

// configChanges reads each parameter args name and checks all of them, so a
// refusal that can be known comes before the first write.
func configChanges(ctx context.Context, srv *pgmo.Server, args []string, reset bool) ([]configChange, error) {
	step := 2
	if reset {
		step = 1
	}
	var changes []configChange
	for i := 0; i < len(args); i += step {
		st, err := srv.SettingByName(ctx, args[i])
		if errors.Is(err, pgmo.ErrNotFound) {
			return nil, unknownSetting(ctx, srv, args[i])
		}
		if err != nil {
			return nil, readError(err)
		}
		if slices.ContainsFunc(changes, func(c configChange) bool { return c.st.Name == st.Name }) {
			if reset {
				continue
			}
			return nil, usageError(st.Name+" is set twice", "Name each parameter once.")
		}
		switch {
		case st.Context == pgmo.ContextInternal:
			return nil, output.NewError(output.CodeUnsupported,
				st.Name+" is read-only: it is fixed when the server is built or initialised", "")
		case !st.CanAlterSystem:
			return nil, output.NewError(output.CodePermissionDenied,
				"the role may not ALTER SYSTEM "+st.Name,
				"It needs a superuser, or: GRANT ALTER SYSTEM ON PARAMETER "+pgsql.QuoteIdent(st.Name)+" TO the role.")
		}
		c := configChange{st: st}
		if !reset {
			c.value = args[i+1]
		}
		changes = append(changes, c)
	}
	return changes, nil
}

// applyConfig is server config set and reset: the reads and checks, the
// writes, the reload, and a second read for what the server now has.
func (d Deps) applyConfig(ctx context.Context, inv *spec.Invocation, reset bool) (*output.Result, error) {
	res := &output.Result{}
	sc, err := d.connectGated(ctx, inv, res)
	if err != nil {
		return res, err
	}
	defer sc.Close()
	srv := sc.Server

	changes, err := configChanges(ctx, srv, inv.Args, reset)
	if err != nil {
		return res, err
	}
	// ALTER SYSTEM granted on a parameter does not carry the reload.
	canReload, err := srv.CanReloadConfiguration(ctx)
	if err != nil {
		return res, readError(err)
	}
	written, reloaded := 0, false
	apply := func(ctx context.Context) error {
		var err error
		for _, c := range changes {
			if reset {
				err = c.st.AlterSystemReset(ctx)
			} else {
				err = c.st.AlterSystemSet(ctx, pgmo.ParameterSetting{Name: c.st.Name, Value: c.value}.Values()...)
			}
			if err != nil {
				break
			}
			written++
		}
		if written == 0 || !canReload {
			return err
		}
		// What landed before a refused one is reloaded, not left in the file.
		var rerr error
		reloaded, rerr = srv.ReloadConfigurationAndWait(ctx, configReloadWait)
		if err == nil && rerr != nil {
			e := writeError(rerr)
			e.Message = "postgresql.auto.conf was written, but reloading the configuration failed: " + e.Message
			return e
		}
		return err
	}
	if dryRun(inv) {
		res.Sets = []output.Set{plannedConfigSet(changes, reset)}
		for _, c := range changes {
			switch {
			case c.st.Source == sourceCommandLine:
				res.Warnings = append(res.Warnings, commandLineWarning(c.st.Name))
			case c.st.Context == pgmo.ContextPostmaster:
				res.Warnings = append(res.Warnings, c.st.Name+" takes effect only at a server restart.")
			}
		}
		if !canReload {
			res.Warnings = append(res.Warnings, "The role may not reload the configuration (EXECUTE on pg_reload_conf): "+
				"the values would be written to postgresql.auto.conf and wait for a reload or a server restart.")
		}
		return res, applyWrite(ctx, inv, res, apply)
	}

	// Writes may have landed although applyWrite failed, so the second read
	// runs either way.
	werr := applyWrite(ctx, inv, res, apply)
	if written == 0 {
		return res, werr
	}
	after := make([]*pgmo.Setting, len(changes))
	for i, c := range changes {
		st, err := srv.SettingByName(ctx, c.st.Name)
		if err != nil {
			if werr != nil {
				return res, werr
			}
			e := readError(err)
			e.Message = "the change ran, but pg_settings could not be read back: " + e.Message
			return res, e
		}
		after[i] = st
	}
	set, warnings := configChangeSet(changes, after, written, reset, canReload)
	res.Sets = []output.Set{set}
	switch {
	case !canReload:
		res.Warnings = append(res.Warnings, "Written to postgresql.auto.conf but not in effect: the role may not reload the "+
			"configuration (EXECUTE on pg_reload_conf), so it waits for a role that may, or a server restart.")
	case !reloaded && werr == nil:
		res.Warnings = append(res.Warnings, fmt.Sprintf("The reload was not seen to take effect within %d s: "+
			"`pgms server config get` shows the value once it has.", int(configReloadWait/time.Second)))
	}
	res.Warnings = append(res.Warnings, warnings...)
	return res, werr
}

// configTextColumn is a text column of the change sets.
func configTextColumn(name string, nullable bool) output.Column {
	return output.Column{Name: name, Type: "text", Nullable: nullable}
}

// requestedValue is c's asked-for value as a cell, NULL for reset.
func requestedValue(c configChange, reset bool) *string {
	if reset {
		return nil
	}
	return ptr(c.value)
}

// plannedConfigSet is a dry run's planned_change set.
func plannedConfigSet(changes []configChange, reset bool) output.Set {
	set := output.Set{Name: "planned_change", Columns: []output.Column{
		configTextColumn("name", false), configTextColumn("current", false), configTextColumn("new", true),
		configTextColumn("unit", true), configTextColumn("context", false),
	}}
	for _, c := range changes {
		set.Rows = append(set.Rows, []*string{ptr(c.st.Name), ptr(c.st.Value), requestedValue(c, reset),
			orNull(c.st.Unit), ptr(string(c.st.Context))})
	}
	set.TotalRowCount = len(set.Rows)
	return set
}

// configChangeSet is a real run's change set and its warnings: the written
// parameters are overridden by the server's command line, wait, are for new
// sessions, or are masked in this session.
// Without a reload (canReload false) nothing is taken by new sessions, and the
// server has not marked a restart-only parameter pending.
func configChangeSet(changes []configChange, after []*pgmo.Setting, written int, reset, canReload bool) (output.Set, []string) {
	set := output.Set{Name: "change", Columns: []output.Column{
		configTextColumn("name", false), configTextColumn("before", false), configTextColumn("requested", true),
		configTextColumn("after", false), configTextColumn("unit", true), configTextColumn("source", false),
		configTextColumn("context", false), {Name: "pending_restart", Type: "bool"},
	}}
	var warnings []string
	for i, c := range changes {
		st := after[i]
		set.Rows = append(set.Rows, []*string{ptr(st.Name), ptr(c.st.Value), requestedValue(c, reset),
			ptr(st.Value), orNull(st.Unit), ptr(st.Source), ptr(string(st.Context)), boolCell(st.PendingRestart)})
		if i >= written {
			continue
		}
		switch {
		case st.Source == sourceCommandLine:
			// First: the server marks such a parameter pending too, though a
			// restart with the same command line changes nothing.
			warnings = append(warnings, commandLineWarning(st.Name))
		case st.PendingRestart || !canReload && st.Context == pgmo.ContextPostmaster:
			running := st.Value
			if running == "" {
				running = "empty"
			}
			w := fmt.Sprintf("%s runs %s until the server restarts.", st.Name, running)
			if strings.EqualFold(st.Name, preloadLibraries) {
				w += " A library that cannot be loaded stops the server from starting: check the names first."
			}
			warnings = append(warnings, w)
		case !canReload && (st.Context == pgmo.ContextBackend || st.Context == pgmo.ContextSuperuserBackend):
		case st.Context == pgmo.ContextBackend || st.Context == pgmo.ContextSuperuserBackend:
			warnings = append(warnings, st.Name+" is taken by sessions started from now on.")
		case st.Source != "configuration file" && st.Source != "default":
			warnings = append(warnings, fmt.Sprintf("This session's %s comes from %s, not from the configuration files, "+
				"so the change does not show here.", st.Name, st.Source))
		}
	}
	set.TotalRowCount = len(set.Rows)
	return set, warnings
}
