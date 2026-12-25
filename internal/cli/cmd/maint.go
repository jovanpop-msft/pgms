package cmd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"

	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/spec"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/dump"
	"github.com/radix29/pgms/internal/maintenance"
)

// maint vacuum, update-stats and index-rebuild: gossms's maint_index.go over
// VACUUM, ANALYZE and REINDEX, run by internal/maintenance, which the TUI's
// Maintenance menu runs too. All are class ddl, as query run classes them.
// Each works in the connection's database (-d).

const (
	optFull         = "full"
	optFreeze       = "freeze"
	optAnalyze      = "analyze"
	optIndex        = "index"
	optConcurrently = "concurrently"
)

// MaintCommands is the maint group: its node and its commands.
func MaintCommands(d Deps) []*spec.Command {
	optional := func(help string) []spec.Arg {
		return []spec.Arg{{Name: "object", Format: "schema.name",
			Help: help + ": schema.name, or a name alone when one schema has it; or --all"}}
	}
	all := spec.Option{Name: optAll, Type: spec.TypeBool,
		Help: "Every relation in the connection's database instead of <object>"}
	const shared = " The statement runs on a session of its own in the connection's database (-d). Needs " +
		"--allow ddl; --dry-run prints the statement. "
	const skipped = "PostgreSQL skips, with a warning and no error, a relation the role may not maintain: " +
		"the warnings carry the server's messages."
	const counters = " Set statistics: the relation's counters before and, on a real run, after (phase, " +
		"live_tuples, dead_tuples, modified_since_analyze, last_vacuum, last_analyze, data_bytes, index_bytes); " +
		"a foreign table has none."
	return slices.Concat(backupCommands(d), checkCommands(d), []*spec.Command{
		{
			Path:    []string{"maint"},
			Summary: "Back up, restore, backup history, check for corruption, vacuum, analyze, reindex, index fragmentation",
			Class:   spec.ClassRead,
		},
		{
			Path:    []string{"maint", "vacuum"},
			Summary: "Vacuum a table or materialized view, or the whole database",
			Description: "VACUUM of <object>, or with --all of every relation the role may vacuum. --full rewrites " +
				"the table and gives its space back, holding an ACCESS EXCLUSIVE lock all the while; --freeze " +
				"freezes every row; --analyze updates the planner's statistics too." + shared + skipped + counters,
			Args: optional("The table or materialized view"),
			Options: slices.Concat(ConnectOptions(), writeOptions(), []spec.Option{
				all,
				{Name: optFull, Type: spec.TypeBool, Help: "FULL: rewrite the table (locks it)"},
				{Name: optFreeze, Type: spec.TypeBool, Help: "FREEZE"},
				{Name: optAnalyze, Type: spec.TypeBool, Help: "ANALYZE too"},
			}),
			Class: spec.ClassDDL,
			Run:   d.maintVacuum,
			Examples: []string{
				"pgms maint vacuum sales.orders --analyze -p dev --allow ddl",
				"pgms maint vacuum sales.orders --full -p dev --allow ddl --dry-run",
				"pgms maint vacuum --all -p dev --allow ddl",
			},
		},
		{
			Path:    []string{"maint", "update-stats"},
			Summary: "Analyze a table, materialized view or foreign table, or the whole database",
			Description: "ANALYZE of <object>, or with --all of every relation the role may analyze: the planner's " +
				"statistics (object stats shows them)." + shared + skipped + counters,
			Args:    optional("The table, materialized view or foreign table"),
			Options: slices.Concat(ConnectOptions(), writeOptions(), []spec.Option{all}),
			Class:   spec.ClassDDL,
			Run:     d.maintUpdateStats,
			Examples: []string{
				"pgms maint update-stats sales.orders -p dev --allow ddl",
				"pgms maint update-stats --all -p dev --allow ddl --dry-run",
			},
		},
		{
			Path:    []string{"maint", "index-rebuild"},
			Summary: "Reindex a table or materialized view: one index, or all of them",
			Description: "REINDEX TABLE of <object>, or REINDEX INDEX of the one --index names (its exact name; " +
				"object indexes lists them). Without --concurrently writes to the table wait until it ends; with " +
				"it they go on, the rebuild is slower, and one that fails leaves an invalid index named …_ccnew " +
				"behind, to be dropped." + shared + "Needs ownership of the relation (or MAINTAIN, 17+); without: " +
				"exit 9. Set indexes: name, valid, size_bytes_before and, on a real run, size_bytes_after.",
			Args: []spec.Arg{relationArg},
			Options: slices.Concat(ConnectOptions(), writeOptions(), []spec.Option{
				{Name: optIndex, Type: spec.TypeString, Help: "The index to rebuild; default every index on the relation"},
				{Name: optConcurrently, Type: spec.TypeBool, Help: "CONCURRENTLY: without blocking writes"},
			}),
			Class: spec.ClassDDL,
			Run:   d.maintIndexRebuild,
			Examples: []string{
				"pgms maint index-rebuild sales.orders --concurrently -p dev --allow ddl",
				"pgms maint index-rebuild sales.orders --index orders_pkey -p dev --allow ddl --dry-run",
			},
		},
	})
}

// backupCommands is maint backup, backup-globals, backup-history and restore.
func backupCommands(d Deps) []*spec.Command {
	database := func(help string) []spec.Arg {
		return []spec.Arg{{Name: "database", Help: help, Required: true}}
	}
	jobs := func(help string) spec.Option { return spec.Option{Name: optJobs, Type: spec.TypeInt, Help: help} }
	pattern := func(name, help string) spec.Option {
		return spec.Option{Name: name, Type: spec.TypeRepeat, Help: help + " (a pg_dump pattern; repeat for more)"}
	}
	flag := func(name, help string) spec.Option { return spec.Option{Name: name, Type: spec.TypeBool, Help: help} }
	return []*spec.Command{
		{
			Path:    []string{"maint", "backup"},
			Summary: "Back up a database with pg_dump to a file on this machine",
			Description: "pg_dump of <database>, written on the machine pgms runs on (not the server's), through a " +
				"staging file renamed over the destination once the dump succeeds. Without --to the file is " +
				"<database>_<yyyymmdd_hhmmss> in the current directory. An existing file is refused (exit 2) unless " +
				"--init --confirm <database> (without --confirm: exit 7); the directory format takes a folder that " +
				"is absent or empty. Needs --allow admin, and pg_dump of the server's major version or newer " +
				"(exit 11). --dry-run prints the command. The backup is added to the backup history. The " +
				"cluster's roles and tablespaces are not in it (maint backup-globals).",
			Args: database("Database to back up, its name exact"),
			Options: slices.Concat(ConnectOptions(), writeOptions(), []spec.Option{
				{Name: optTo, Type: spec.TypeString, Help: "File, or folder for --format directory, to write"},
				{Name: optFormat, Type: spec.TypeEnum, Enum: []string{"custom", "directory", "tar", "plain"},
					Default: "custom", Help: "Dump format; plain is an SQL script"},
				contentsOption("Definitions and data, or one of them; post-data is indexes, constraints, triggers and rules, pre-data the other definitions"),
				{Name: optCompression, Type: spec.TypeEnum,
					Enum: []string{dump.CompressNone, dump.CompressGzip, dump.CompressLZ4, dump.CompressZstd},
					Help: "Compression; default pg_dump's (gzip for custom and directory). lz4 and zstd need pg_dump 16"},
				jobs("Tables dumped at once, directory format only"),
				pattern(optSchema, "Only these schemas"), pattern(optExcludeSchema, "Leave these schemas out"),
				pattern(optTable, "Only these tables"), pattern(optExcludeTable, "Leave these tables out"),
				pattern(optExcludeTabData, "Leave these tables' rows out"),
				flag(optNoPrivileges, "Leave GRANT and REVOKE out"),
				flag(optNoOwner, "Leave ownership out (plain format; an archive's is maint restore's choice, as the next three)"),
				flag(optClean, "Drop each object before creating it (plain format)"),
				flag(optIfExists, "Drop with IF EXISTS (needs --clean)"),
				flag(optCreate, "Create the database and connect to it (plain format)"),
				flag(optInit, "Overwrite the file --to names (needs --confirm)"),
				{Name: optConfirm, Type: spec.TypeString, Help: "The database's name again, exactly as given: accepts --init"},
			}),
			Class: spec.ClassAdmin,
			Run:   d.maintBackup,
			Examples: []string{
				"pgms maint backup sales -p dev --allow admin --dry-run",
				"pgms maint backup sales --to /var/backups/sales.dump -p dev --allow admin",
				"pgms maint backup sales --format directory --jobs 4 --to sales_dir -p dev --allow admin",
			},
		},
		globalsCommand(d),
		{
			Path:    []string{"maint", "backup-history"},
			Summary: "List the backups pgms ran of this cluster's databases",
			Description: "PostgreSQL records no backup: this is the history the TUI, maint backup and maint backup-globals write on this " +
				"machine, for the server connected to, whatever address reached it (server is the one used), newest first. A backup taken by anything else, or from " +
				"another machine, is not in it; exists is false for a file since moved or deleted. --all includes " +
				"the cluster's globals (database NULL). --last keeps one row per database, NULL with a warning when " +
				"the history holds none.",
			Args: []spec.Arg{{Name: "database", Help: "Database whose backups to list, its name exact; or --all"}},
			Options: append(ConnectOptions(),
				flag(optAll, "Every database instead of <database>"),
				flag(optLast, "Only the newest backup, per database"),
				spec.Option{Name: optSince, Type: spec.TypeString,
					Help: "Only backups started since: 2006-01-02, '2006-01-02 15:04' or RFC 3339"},
				spec.Option{Name: optTop, Type: spec.TypeInt, Default: strconv.Itoa(defaultHistoryTop),
					Help: "Keep this many, the newest first (not with --last)"},
			),
			Class: spec.ClassRead,
			Run:   d.maintBackupHistory,
			Examples: []string{
				"pgms maint backup-history sales -p prod-ro",
				"pgms maint backup-history --all --last -p prod-ro -o json",
			},
		},
		{
			Path:    []string{"maint", "restore"},
			Summary: "Restore a pg_dump archive into a database with pg_restore",
			Description: "pg_restore of --from, an archive on this machine (custom, tar or directory; a plain script " +
				"is run with psql -f), into <database>, which is created from template0 when the server has " +
				"none. With --create pg_restore creates the archive's own database, which <database> must name. A " +
				"database that exists needs --confirm with its name (exit 7). Needs --allow admin. pg_restore goes " +
				"on past a failed statement and then fails: what it restored stays, unless --single-transaction. " +
				"--dry-run reads the archive and prints the command.",
			Args: database("Database to restore into, its name exact"),
			Options: slices.Concat(ConnectOptions(), writeOptions(), []spec.Option{
				{Name: optFrom, Type: spec.TypeString, Help: "Archive file or directory-format folder (required)"},
				flag(optCreate, "Create the archive's database, set up as dumped"),
				flag(optClean, "Drop each object before creating it (with --create, the database)"),
				flag(optIfExists, "Drop with IF EXISTS (needs --clean)"),
				flag(optSingleTransaction, "All or nothing"),
				jobs("Entries restored at once, custom and directory formats"),
				flag(optNoOwner, "Leave ownership out: the objects belong to the connected role"),
				flag(optNoPrivileges, "Leave GRANT and REVOKE out"),
				flag(optNoComments, "Leave COMMENT ON out"),
				flag(optNoTablespaces, "Leave tablespaces out: everything goes to the database's default one"),
				contentsOption("What of the archive to restore; data and post-data need its tables there already"),
				flag(optDisableTriggers, "Disable the tables' triggers while their data loads (--contents data; needs a superuser)"),
				{Name: optRole, Type: spec.TypeString, Help: "Restore as this role (SET ROLE), its name exact"},
				{Name: optConfirm, Type: spec.TypeString, Help: "The database's name again: accepts writing into one that exists"},
			}),
			Class: spec.ClassAdmin,
			Run:   d.maintRestore,
			Examples: []string{
				"pgms maint restore sales_copy --from sales.dump -p dev --allow admin",
				"pgms maint restore sales --from sales.dump --create --clean --confirm sales -p dev --allow admin --dry-run",
			},
		},
	}
}

func (d Deps) maintVacuum(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	op := maintenance.Op{Command: maintenance.Vacuum, Full: inv.Values[optFull].(bool),
		Freeze: inv.Values[optFreeze].(bool), Analyze: inv.Values[optAnalyze].(bool)}
	return d.maintainObject(ctx, inv, op, []string{kindTable, kindMaterializedView}, "table or materialized view")
}

func (d Deps) maintUpdateStats(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	return d.maintainObject(ctx, inv, maintenance.Op{Command: maintenance.Analyze},
		[]string{kindTable, kindMaterializedView, kindForeignTable}, "table, materialized view or foreign table")
}

// objectOrAll is the <object>-or-"--all" pair, checked before connecting: the
// object, "" for --all.
func objectOrAll(inv *spec.Invocation) (string, error) {
	all, name := inv.Values[optAll].(bool), ""
	if len(inv.Args) > 0 {
		name = inv.Args[0]
	}
	switch {
	case all && len(inv.Args) > 0:
		return "", usageError("give an <object> or --all, not both", "")
	case !all && name == "":
		return "", usageError("give an <object> or --all", "Name a relation, or pass --all for the whole database.")
	}
	return name, nil
}

// maintTarget resolves arg in the connection's database as one of kinds:
// the maintenance target, and the object found.
func maintTarget(ctx context.Context, dbase *pgmo.Database, arg string, kinds []string, what string) (maintenance.Target, *pgmo.SearchResult, error) {
	n, err := parseObjectName(arg, dbase.Name)
	if err != nil {
		return maintenance.Target{}, nil, err
	}
	o, err := resolveObjectOf(ctx, dbase, n, kinds, what)
	if err != nil {
		return maintenance.Target{}, nil, err
	}
	return maintenance.Target{Scope: maintenance.ScopeRelation, DBName: dbase.Name, Schema: o.Schema,
		Relation: o.Name, MaterializedView: kindOf(o.Type) == kindMaterializedView}, o, nil
}

// maintainObject is vacuum and update-stats: op on one relation or, with
// --all, the database.
func (d Deps) maintainObject(ctx context.Context, inv *spec.Invocation, op maintenance.Op, kinds []string, what string) (*output.Result, error) {
	name, err := objectOrAll(inv)
	if err != nil {
		return nil, err
	}
	res := &output.Result{}
	sc, err := d.connectGated(ctx, inv, res)
	if err != nil {
		return res, err
	}
	defer sc.Close()
	dbase := sc.Server.DatabaseRef(sc.Server.CurrentDatabase())

	if name == "" {
		op.Target = maintenance.Target{Scope: maintenance.ScopeDatabase, DBName: dbase.Name}
		res.Fields = []output.Field{{Key: "database", Value: dbase.Name}, {Key: "operation", Value: op.Statement()}}
		return res, d.applyMaintenance(ctx, inv, res, sc, op)
	}

	target, o, err := maintTarget(ctx, dbase, name, kinds, what)
	if err != nil {
		return res, err
	}
	op.Target = target
	res.Fields = append(objectFields(o), output.Field{Key: "operation", Value: op.Statement()})
	counted := kindOf(o.Type) != kindForeignTable
	set := output.Set{Name: "statistics", Columns: []output.Column{
		{Name: "phase", Type: "text"}, {Name: "live_tuples", Type: "int8"}, {Name: "dead_tuples", Type: "int8"},
		{Name: "modified_since_analyze", Type: "int8"}, {Name: "last_vacuum", Type: "timestamptz", Nullable: true},
		{Name: "last_analyze", Type: "timestamptz", Nullable: true}, {Name: "data_bytes", Type: "int8"},
		{Name: "index_bytes", Type: "int8"},
	}}
	read := func(phase string) error {
		row, err := counterRow(ctx, dbase, target, phase)
		if err != nil {
			return err
		}
		if row != nil {
			set.Rows = append(set.Rows, row)
			set.TotalRowCount = len(set.Rows)
		}
		return nil
	}
	if counted {
		if err := read("before"); err != nil {
			return res, readError(err)
		}
	}
	if err := d.applyMaintenance(ctx, inv, res, sc, op); err != nil {
		return res, err
	}
	if counted {
		if !dryRun(inv) {
			if err := read("after"); err != nil {
				res.Warnings = append(res.Warnings, "The statistics were not read back: "+readError(err).Message)
			}
		}
		res.Sets = []output.Set{set}
	}
	return res, nil
}

// counterRow is the statistics set's row for t now; nil when the server
// keeps no counters for it.
func counterRow(ctx context.Context, dbase *pgmo.Database, t maintenance.Target, phase string) ([]*string, error) {
	stats, err := dbase.TableStats(ctx, pgmo.ObjectFilter{
		Schema: []pgmo.TextCriterion{{Op: pgmo.TextEquals, Value: pgsql.QuoteIdent(t.Schema)}},
		Name:   []pgmo.TextCriterion{{Op: pgmo.TextEquals, Value: pgsql.QuoteIdent(t.Relation)}}})
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(stats, func(s *pgmo.TableStats) bool { return s.Schema == t.Schema && s.Name == t.Relation })
	if i < 0 {
		return nil, nil
	}
	s := stats[i]
	var size pgmo.TableSize
	if t.MaterializedView {
		var m *pgmo.MaterializedView
		if m, err = dbase.MaterializedViewByName(ctx, t.Schema, t.Relation); err == nil {
			size, err = m.Size(ctx)
		}
	} else {
		var tb *pgmo.Table
		if tb, err = dbase.TableByName(ctx, t.Schema, t.Relation); err == nil {
			size, err = tb.Size(ctx)
		}
	}
	if err != nil {
		return nil, err
	}
	return []*string{ptr(phase), int64Cell(s.LiveTuples), int64Cell(s.DeadTuples), int64Cell(s.ModifiedSinceAnalyze),
		timeCell(s.LastVacuum), timeCell(s.LastAnalyze), int64Cell(size.Data), int64Cell(size.Indexes)}, nil
}

// applyMaintenance is applyWrite for op: the run's session and notices on a
// real run, the statement collected on a dry one. The server's warnings and
// notices become the result's.
func (d Deps) applyMaintenance(ctx context.Context, inv *spec.Invocation, res *output.Result, sc *db.ServerConn, op maintenance.Op) error {
	return applyWrite(ctx, inv, res, func(ctx context.Context) error {
		if dryRun(inv) {
			return maintenance.Exec(ctx, sc.Server, op)
		}
		r, err := d.Maintain(ctx, sc.Server, op)
		res.Warnings = append(res.Warnings, r.Notices...)
		return err
	})
}

// RunMaintenance is Deps.Maintain: maintenance.Run, its progress unreported.
func RunMaintenance(ctx context.Context, srv *pgmo.Server, op maintenance.Op) (maintenance.Result, error) {
	return maintenance.Run(ctx, srv, op, 0, nil)
}

func (d Deps) maintIndexRebuild(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	index, _ := inv.Values[optIndex].(string)
	if inv.Given[optIndex] && index == "" {
		return nil, usageError("--"+optIndex+": empty name", "Leave --index out for every index.")
	}
	res := &output.Result{}
	sc, err := d.connectGated(ctx, inv, res)
	if err != nil {
		return res, err
	}
	defer sc.Close()
	dbase := sc.Server.DatabaseRef(sc.Server.CurrentDatabase())
	target, o, err := maintTarget(ctx, dbase, inv.Args[0], []string{kindTable, kindMaterializedView},
		"table or materialized view")
	if err != nil {
		return res, err
	}
	op := maintenance.Op{Command: maintenance.Reindex, Concurrently: inv.Values[optConcurrently].(bool)}

	indexes, err := indexSizes(ctx, dbase, target)
	if err != nil {
		return res, readError(err)
	}
	if len(indexes) == 0 {
		return res, usageError(o.Identity+" has no index to rebuild", "")
	}
	if index != "" {
		i := slices.IndexFunc(indexes, func(x indexSize) bool { return x.name == index })
		if i < 0 {
			names := slicex.Map(indexes, func(x indexSize) string { return x.name })
			return res, output.NewError(output.CodeNotFound, fmt.Sprintf("no index %s on %s", pgsql.QuoteIdent(index), o.Identity),
				"Its indexes: "+strings.Join(names, ", ")+".")
		}
		indexes = indexes[i : i+1]
		target.Scope, target.Index = maintenance.ScopeIndex, index
	}
	op.Target = target
	res.Fields = append(objectFields(o),
		output.Field{Key: "index", Value: index, Null: index == ""},
		output.Field{Key: "operation", Value: op.Statement()})

	if err := d.applyMaintenance(ctx, inv, res, sc, op); err != nil {
		if e, ok := errors.AsType[*output.Error](err); ok && op.Concurrently && e.SQL != nil &&
			e.Code != output.CodePermissionDenied {
			e.Hint = "A failed concurrent rebuild may leave an invalid index named …_ccnew: object indexes shows " +
				"it (valid false); drop it before retrying."
		}
		return res, err
	}

	cols := []output.Column{{Name: "name", Type: "text"}, {Name: "valid", Type: "bool"},
		{Name: "size_bytes_before", Type: "int8"}}
	after := map[string]indexSize{}
	if !dryRun(inv) {
		cols = append(cols, output.Column{Name: "size_bytes_after", Type: "int8", Nullable: true})
		now, err := indexSizes(ctx, dbase, target)
		if err != nil {
			res.Warnings = append(res.Warnings, "The indexes were not read back: "+readError(err).Message)
		}
		for _, x := range now {
			after[x.name] = x
		}
	}
	set := output.Set{Name: "indexes", Columns: cols}
	for _, x := range indexes {
		valid := x.valid
		a, read := after[x.name]
		if read {
			valid = a.valid
		}
		row := []*string{ptr(x.name), boolCell(valid), int64Cell(x.size)}
		if !dryRun(inv) {
			var size *string
			if read {
				size = int64Cell(a.size)
			}
			row = append(row, size)
		}
		set.Rows = append(set.Rows, row)
	}
	set.TotalRowCount = len(set.Rows)
	res.Sets = []output.Set{set}
	return res, nil
}

// indexSize is one index of index-rebuild's relation.
type indexSize struct {
	name  string
	valid bool
	size  int64
}

// indexSizes is the indexes of t's relation with their sizes.
func indexSizes(ctx context.Context, dbase *pgmo.Database, t maintenance.Target) ([]indexSize, error) {
	var (
		idx   []*pgmo.Index
		sizes []*pgmo.IndexSize
		err   error
	)
	if t.MaterializedView {
		var m *pgmo.MaterializedView
		if m, err = dbase.MaterializedViewByName(ctx, t.Schema, t.Relation); err == nil {
			if idx, err = m.Indexes(ctx); err == nil {
				sizes, err = m.IndexSizes(ctx)
			}
		}
	} else {
		var tb *pgmo.Table
		if tb, err = dbase.TableByName(ctx, t.Schema, t.Relation); err == nil {
			if idx, err = tb.Indexes(ctx); err == nil {
				sizes, err = tb.IndexSizes(ctx)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	byOID := map[pgmo.OID]int64{}
	for _, s := range sizes {
		byOID[s.OID] = s.Size
	}
	return slicex.Map(idx, func(x *pgmo.Index) indexSize {
		return indexSize{name: x.Name, valid: x.Valid, size: byOID[x.OID]}
	}), nil
}
