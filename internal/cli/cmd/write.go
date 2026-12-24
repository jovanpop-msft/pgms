package cmd

import (
	"context"
	"errors"
	"strconv"

	"github.com/radix29/pgmo"

	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/safety"
	"github.com/radix29/pgms/internal/cli/spec"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
)

// The shared write layer, gossms's write.go: what every command that changes
// the server goes through. --allow and --dry-run are the writing commands'
// own options, not globals, so a read command neither accepts nor advertises
// a flag that would do nothing there.

// optConfirm is --confirm: the target's name again, for a change that no
// opposite command undoes.
const optConfirm = "confirm"

// writeOptions is --allow and --dry-run: the options a writing command adds
// to its own.
func writeOptions() []spec.Option {
	return []spec.Option{
		{Name: optAllow, Type: spec.TypeEnum, Enum: classNames(), Default: string(spec.ClassRead),
			Help: "Highest operation class the command may reach; the profile's ceiling (max_allow) caps it"},
		{Name: optDryRun, Type: spec.TypeBool,
			Help: "Read what the change needs and print the SQL it would run, without running it"},
	}
}

// dryRun reports whether inv asked for --dry-run.
func dryRun(inv *spec.Invocation) bool {
	v, _ := inv.Values[optDryRun].(bool)
	return v
}

// gate is a writing command's class check, made before it connects: a
// refused change never reaches the server, and --dry-run is refused alike.
// The command's Class is checked against --allow capped by the profile's
// ceiling, with query run's wording and hints. A refusal is BLOCKED (exit 7)
// and res names the classes; there are no statements to list. A command that
// passes is next checked against the audit log: one that cannot be written
// refuses the change (and its dry run) too. It returns the configuration and
// profile the command then connects through.
func (d Deps) gate(inv *spec.Invocation, res *output.Result) (*config.Config, string, error) {
	return d.gateClass(inv, res, inv.Command.Class)
}

// gateClass is gate for a command whose class depends on its options
// (data import --truncate-first is ddl).
func (d Deps) gateClass(inv *spec.Invocation, res *output.Result, class spec.Class) (*config.Config, string, error) {
	inv.Audit.Class = class
	cfg, profile, ceiling, err := d.profileCeiling(inv)
	if err != nil {
		return nil, "", err
	}
	noteTarget(inv, cfg, profile)
	p := safety.Policy{Allow: spec.Class(inv.Values[optAllow].(string)), Ceiling: ceiling}
	if b := p.Refuse(inv.Command.Name(), class); b != nil {
		res.Fields = append(res.Fields,
			output.Field{Key: "detectedClass", Value: string(b.Detected)},
			output.Field{Key: "allowedClass", Value: string(b.Allowed)})
		return nil, "", blockedError(b)
	}
	if err := checkAudit(inv); err != nil {
		return nil, "", err
	}
	return cfg, profile, nil
}

// connectGated is connectServer for a writing command: the gate first, then
// the connection. The caller closes the ServerConn.
func (d Deps) connectGated(ctx context.Context, inv *spec.Invocation, res *output.Result) (*db.ServerConn, error) {
	cfg, profile, err := d.gate(inv, res)
	if err != nil {
		return nil, err
	}
	_, sc, err := d.dial(ctx, inv, cfg, profile, false, res)
	return sc, err
}

// applyWrite runs write, the command's pgmo writes. Under --dry-run it runs
// them inside pgmo.WithScript instead: nothing reaches the server, and the
// sql field is exactly what pgmo would have sent. res gains dryRun either
// way, after the command's own fields, so a caller reads one shape; the
// status stays ok. Reads made with ctx before or after are real reads in
// both cases.
func applyWrite(ctx context.Context, inv *spec.Invocation, res *output.Result, write func(context.Context) error) error {
	dry := dryRun(inv)
	res.Fields = append(res.Fields, output.Field{Key: "dryRun", Value: strconv.FormatBool(dry)})
	if !dry {
		if err := write(ctx); err != nil {
			return writeError(err)
		}
		return nil
	}
	sctx, script := pgmo.WithScript(ctx)
	if err := write(sctx); err != nil {
		return writeError(err)
	}
	res.Fields = append(res.Fields, output.Field{Key: "sql", Value: script.String(), Verbatim: true})
	return nil
}

// writeError is readError for a pgmo write: the permission hint speaks of a
// change.
func writeError(err error) *output.Error {
	if e, ok := errors.AsType[*output.Error](err); ok {
		// The command explained the failure itself.
		return e
	}
	e := readError(err)
	if e.Code == output.CodePermissionDenied && e.SQL != nil {
		e.Hint = "The role lacks a privilege this change needs: the message names it. " +
			"Use a role that has it, or have it granted."
	}
	return e
}

// confirmRefusal is err, a command's --confirm check made before gate, after
// noting where the call would connect when err refuses it (BLOCKED): the
// refusal's audit line then names its target as a gated one does. A profile
// that cannot be read leaves the target empty; the refusal stands.
func (d Deps) confirmRefusal(inv *spec.Invocation, err error) error {
	if e, ok := errors.AsType[*output.Error](err); ok && e.Code == output.CodeBlocked {
		if cfg, profile, _, perr := d.profileCeiling(inv); perr == nil {
			noteTarget(inv, cfg, profile)
		}
	}
	return err
}
