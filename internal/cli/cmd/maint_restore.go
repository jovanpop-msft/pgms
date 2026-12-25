package cmd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"

	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/spec"
	"github.com/radix29/pgms/internal/dump"
)

// maint restore: gossms's maint_restore.go over pg_restore, as the TUI's
// Restore Database runs it.

const (
	optList              = "list"
	optCreate            = "create"
	optClean             = "clean"
	optIfExists          = "if-exists"
	optSingleTransaction = "single-transaction"
	optNoOwner           = "no-owner"
	optNoPrivileges      = "no-privileges"
	optNoComments        = "no-comments"
	optNoTablespaces     = "no-tablespaces"
	optDisableTriggers   = "disable-triggers"
)

// restoreRequest is maint restore's options, checked before connecting.
func restoreRequest(inv *spec.Invocation) (dump.RestoreOptions, error) {
	flag := func(name string) bool { v, _ := inv.Values[name].(bool); return v }
	o := dump.RestoreOptions{Create: flag(optCreate), Clean: flag(optClean), IfExists: flag(optIfExists),
		SingleTransaction: flag(optSingleTransaction), NoOwner: flag(optNoOwner), NoPrivileges: flag(optNoPrivileges),
		Contents: contentsValue(inv), NoComments: flag(optNoComments), NoTablespaces: flag(optNoTablespaces),
		DisableTriggers: flag(optDisableTriggers)}
	o.Role, _ = inv.Values[optRole].(string)
	from, _ := inv.Values[optFrom].(string)
	o.Path = dump.ArchivePath(from)
	var err error
	if o.Jobs, err = jobsValue(inv); err != nil {
		return o, err
	}
	switch {
	case strings.TrimSpace(inv.Args[0]) == "":
		err = usageError("the database name is empty", "")
	case o.Path == "":
		err = usageError("--from: a backup file is required", "")
	case inv.Given[optRole] && strings.TrimSpace(o.Role) == "":
		err = usageError("--role: empty name", "")
	default:
		if e := o.Check(); e != nil {
			err = usageError(e.Error(), "")
		}
	}
	return o, err
}

func (d Deps) maintRestore(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	o, err := restoreRequest(inv)
	if err != nil {
		return nil, err
	}
	name := inv.Args[0]
	res := &output.Result{}
	cfg, profile, err := d.gate(inv, res)
	if err != nil {
		return res, err
	}
	// The archive is read before connecting: a wrong path never dials.
	client, err := d.findTool(ctx, dump.PgRestore, cfg)
	if err != nil {
		return res, err
	}
	archive, err := d.Tools.List(client, ctx, o.Path)
	if err != nil {
		return res, usageError(err.Error(), "--from takes a custom, tar or directory dump; a plain script is run with psql -f.")
	}
	if o.Jobs > 1 && archive.Format == dump.FormatTar {
		return res, usageError("parallel jobs need the custom or directory format; this is a tar archive", "")
	}
	if o.Create && archive.Database != name {
		return res, usageError(fmt.Sprintf("--create restores the archive's own database, %q, not %q", archive.Database, name),
			"Name "+archive.Database+", or leave --create out to restore into "+name+".")
	}
	_, sc, err := d.dial(ctx, inv, cfg, profile, false, res)
	if err != nil {
		return res, err
	}
	defer sc.Close()
	dbs, err := sc.Server.Databases(ctx, pgmo.ObjectFilter{})
	if err != nil {
		return res, readError(err)
	}
	names := slicex.Map(dbs, func(x *pgmo.Database) string { return x.Name })
	exists := slices.Contains(names, name)
	res.Database = name

	confirm, _ := inv.Values[optConfirm].(string)
	switch {
	case exists && confirm != name:
		msg := fmt.Sprintf("database %q exists: a restore writes into it", name)
		if o.Create {
			msg = fmt.Sprintf("database %q exists: --create --clean drops it", name)
		}
		if inv.Given[optConfirm] {
			msg += fmt.Sprintf("; --confirm %q is not its name as given", confirm)
		}
		return res, output.NewError(output.CodeBlocked, msg, "Add --confirm "+name+" to accept it, or restore into a new name.")
	case !exists && o.Contents.NeedsTables():
		return res, output.NewError(output.CodeNotFound, fmt.Sprintf("database %q does not exist", name),
			"--contents "+inv.Values[optContents].(string)+" restores into tables that are there already: restore the rest first.")
	case !exists && inv.Given[optConfirm]:
		return res, usageError("--confirm is for a database that exists", "Leave --confirm out: nothing is overwritten.")
	case exists && o.Create && !o.Clean:
		return res, usageError(fmt.Sprintf("database %q already exists: --create makes it anew", name),
			"Add --clean to drop it first, or leave --create out to restore into it.")
	case exists && o.Create && name == sc.Server.CurrentDatabase():
		return res, usageError(fmt.Sprintf("the connection is to %q, so it cannot be dropped", name),
			"Connect to another database (-d).")
	}
	// With --create pg_restore connects elsewhere first: never the database
	// it creates.
	connectTo := name
	if o.Create {
		connectTo = "template1"
		if name != "postgres" && slices.Contains(names, "postgres") {
			connectTo = "postgres"
		}
	}
	co, err := toolConnection(sc)
	if err != nil {
		return res, err
	}
	if err := client.CheckServer(sc.Server.Version()); err != nil {
		return res, output.NewError(output.CodeUnsupported, err.Error(), "")
	}
	if o.SingleTransaction {
		if err := client.SingleTransactionError(sc.Server.Version()); err != nil {
			return res, output.NewError(output.CodeUnsupported, err.Error(), "Leave --single-transaction out.")
		}
	}
	command, err := client.RestoreCommandLine(co, connectTo, o)
	if err != nil {
		return res, usageError(err.Error(), "")
	}
	createFirst := !exists && !o.Create
	res.Fields = []output.Field{
		{Key: "database", Value: name},
		{Key: "from", Value: o.Path},
		{Key: "format", Value: archive.Format.String()},
		{Key: "sourceDatabase", Value: archive.Database},
		{Key: "entries", Value: strconv.Itoa(len(archive.Entries))},
		{Key: "createsDatabase", Value: boolText(!exists || o.Create)},
		{Key: "client", Value: client.String()},
		{Key: "dryRun", Value: boolText(dryRun(inv))},
	}
	create := func(ctx context.Context) error {
		_, err := sc.Server.CreateDatabase(ctx, pgmo.CreateDatabaseRequest{Name: name, Template: "template0"})
		return err
	}
	if dryRun(inv) {
		if createFirst {
			sctx, script := pgmo.WithScript(ctx)
			if err := create(sctx); err != nil {
				return res, writeError(err)
			}
			res.Fields = append(res.Fields, output.Field{Key: "sql", Value: script.String(), Verbatim: true})
		}
		res.Fields = append(res.Fields, output.Field{Key: "command", Value: command, Verbatim: true})
		return res, nil
	}

	if createFirst {
		if err := create(ctx); err != nil {
			return res, writeError(err)
		}
	} else if o.Create && exists {
		sc.Server.ReleaseDatabase(ctx, name)
	}
	o.Progress = func(line string) { log.Printf("maint restore: %s", line) }
	r, err := d.Tools.Restore(client, ctx, co, sc.Server.Version(), connectTo, o)
	if err != nil {
		e := toolError(err)
		if oe, ok := errors.AsType[*output.Error](e); ok && !o.SingleTransaction {
			oe.Hint = strings.TrimSpace(oe.Hint + " What pg_restore restored before and past the failure stays in the database.")
		}
		return res, e
	}
	res.Warnings = append(res.Warnings, r.Warnings...)
	return res, nil
}
