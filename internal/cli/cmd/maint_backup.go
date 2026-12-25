package cmd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/radix29/pgmo"

	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/spec"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/dump"
)

// maint backup and backup-history: gossms's maint_backup.go over pg_dump, as
// the TUI's Back Up Database runs it (internal/dump). The history is the
// local one the TUI writes (config.Backups): PostgreSQL keeps none. maint
// restore is in maint_restore.go.

const (
	optFormat          = "format"
	optContents        = "contents"
	optCompression     = "compression"
	optJobs            = "jobs"
	optExcludeSchema   = "exclude-schema"
	optTable           = "table"
	optExcludeTable    = "exclude-table"
	optExcludeTabData  = "exclude-table-data"
	optInit            = "init"
	optLast            = "last"
	defaultHistoryTop  = 50
	maxDumpJobs        = 128
	backupFileTimeForm = "20060102_150405"
)

// DumpTools is pg_dump, pg_restore and pg_dumpall as the maint commands run them;
// ClientTools is the real one.
type DumpTools struct {
	Find func(ctx context.Context, tool dump.Tool, dir string) (*dump.Client, error)
	Dump func(c *dump.Client, ctx context.Context, co pgmo.ConnectionOptions, server pgmo.ServerVersion, database string, o dump.DumpOptions) (*dump.DumpResult, error)
	// Unmatched is a sentence for each exclude pattern that matches nothing.
	Unmatched func(c *dump.Client, ctx context.Context, co pgmo.ConnectionOptions, database string, o dump.DumpOptions) ([]string, error)
	List      func(c *dump.Client, ctx context.Context, path string) (*dump.Archive, error)
	Restore   func(c *dump.Client, ctx context.Context, co pgmo.ConnectionOptions, server pgmo.ServerVersion, database string, o dump.RestoreOptions) (*dump.RestoreResult, error)
	Globals   func(c *dump.Client, ctx context.Context, co pgmo.ConnectionOptions, server pgmo.ServerVersion, o dump.GlobalsOptions) (*dump.DumpResult, error)
}

// ClientTools is the installed client programs.
func ClientTools() DumpTools {
	return DumpTools{Find: dump.Find, Dump: (*dump.Client).Dump, Unmatched: (*dump.Client).UnmatchedExcludes,
		List: (*dump.Client).List, Restore: (*dump.Client).Restore, Globals: (*dump.Client).DumpGlobals}
}

// backupNow is the clock a default backup file is named by and a history
// record stamped with; tests fix it.
var backupNow = time.Now

// dumpContents are --contents' values.
var dumpContents = []struct {
	name, history string
	c             dump.Contents
}{
	{"all", "schema and data", dump.ContentsAll},
	{"schema", "schema only", dump.ContentsSchema},
	{"data", "data only", dump.ContentsData},
	{"pre-data", "pre-data section", dump.ContentsPreData},
	{"post-data", "post-data section", dump.ContentsPostData},
}

// contentsOption is --contents, contentsValue its value.
func contentsOption(help string) spec.Option {
	o := spec.Option{Name: optContents, Type: spec.TypeEnum, Default: dumpContents[0].name, Help: help}
	for _, c := range dumpContents {
		o.Enum = append(o.Enum, c.name)
	}
	return o
}

func contentsValue(inv *spec.Invocation) dump.Contents {
	name := inv.Values[optContents].(string)
	for _, c := range dumpContents {
		if c.name == name {
			return c.c
		}
	}
	return dump.ContentsAll
}

// jobsValue is --jobs, 1 when not given.
func jobsValue(inv *spec.Invocation) (int, error) {
	if !inv.Given[optJobs] {
		return 1, nil
	}
	n := inv.Values[optJobs].(int)
	if n < 1 || n > maxDumpJobs {
		return 0, usageError(fmt.Sprintf("--%s: %d is not a number from 1 to %d", optJobs, n, maxDumpJobs), "")
	}
	return n, nil
}

// backupRequest is maint backup's options, checked before connecting; its
// Path is empty when --to was not given.
func backupRequest(inv *spec.Invocation) (dump.DumpOptions, error) {
	var o dump.DumpOptions
	if strings.TrimSpace(inv.Args[0]) == "" {
		return o, usageError("the database name is empty", "")
	}
	format := inv.Values[optFormat].(string)
	for f := dump.FormatCustom; f <= dump.FormatPlain; f++ {
		if f.String() == format {
			o.Format = f
		}
	}
	o.Contents = contentsValue(inv)
	flag := func(name string) bool { v, _ := inv.Values[name].(bool); return v }
	o.NoOwner, o.NoPrivileges = flag(optNoOwner), flag(optNoPrivileges)
	o.Create, o.Clean, o.IfExists = flag(optCreate), flag(optClean), flag(optIfExists)
	if err := o.CheckSwitches(); err != nil {
		return o, usageError(err.Error(), "")
	}
	o.Compression, _ = inv.Values[optCompression].(string)
	var err error
	if o.Jobs, err = jobsValue(inv); err != nil {
		return o, err
	}
	if o.Jobs > 1 && o.Format != dump.FormatDirectory {
		return o, usageError("--jobs is for the directory format", "Add --format directory.")
	}
	for _, f := range []struct {
		opt string
		to  *[]string
	}{
		{optSchema, &o.Schemas}, {optExcludeSchema, &o.ExcludeSchemas},
		{optTable, &o.Tables}, {optExcludeTable, &o.ExcludeTables}, {optExcludeTabData, &o.ExcludeTableData},
	} {
		*f.to, _ = inv.Values[f.opt].([]string)
		if slices.ContainsFunc(*f.to, func(p string) bool { return strings.TrimSpace(p) == "" }) {
			return o, usageError("--"+f.opt+": empty pattern", "")
		}
	}
	if inv.Given[optTo] {
		if o.Path = inv.Values[optTo].(string); strings.TrimSpace(o.Path) == "" {
			return o, usageError("--to: empty path", "Name the backup file, or leave --to out.")
		}
	}
	return o, initConfirmed(inv)
}

// initConfirmed is --init's --confirm, gossms's: the database's name again.
func initConfirmed(inv *spec.Invocation) error {
	name := inv.Args[0]
	if !inv.Values[optInit].(bool) {
		if inv.Given[optConfirm] {
			return usageError("--confirm is for --init", "Leave --confirm out: without --init nothing is overwritten.")
		}
		return nil
	}
	if confirm, _ := inv.Values[optConfirm].(string); confirm != name {
		msg := "--init overwrites the file --to names"
		if inv.Given[optConfirm] {
			msg += fmt.Sprintf("; --confirm %q is not the database's name as given", confirm)
		}
		return output.NewError(output.CodeBlocked, msg, "Add --confirm "+name+" to accept it.")
	}
	return nil
}

// backupFileName is the default file a backup of database is written to at
// t, the TUI's: <db>_<yyyymmdd_hhmmss><ext>, a compressed plain script's
// ending naming its method.
func backupFileName(database string, o dump.DumpOptions, t time.Time) string {
	name := fileNamePart(database) + "_" + t.Format(backupFileTimeForm) + o.Format.Ext()
	if o.Format == dump.FormatPlain {
		name += map[string]string{dump.CompressGzip: ".gz", dump.CompressLZ4: ".lz4", dump.CompressZstd: ".zst"}[o.Compression]
	}
	return name
}

// fileNamePart is a database's name as part of a file name on any platform:
// tuikit's core.SafeFileName, which the command line may not import. The
// time that follows keeps it from being a Windows device name or ending in a
// dot.
func fileNamePart(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`\/:*?"<>|`, r) {
			return '_'
		}
		return r
	}, name)
	// PostgreSQL's names are 63 bytes at most: no cap is needed.
	return name
}

// findTool is the client tool, from the configured directory or PATH.
func (d Deps) findTool(ctx context.Context, tool dump.Tool, cfg *config.Config) (*dump.Client, error) {
	c, err := d.Tools.Find(ctx, tool, cfg.ClientToolsDir)
	if err != nil {
		return nil, output.NewError(output.CodeUnsupported, err.Error(),
			"Install the PostgreSQL client programs, or set client_tools_dir in the configuration to their directory.")
	}
	return c, nil
}

// toolConnection is the connection options a client tool connects with.
func toolConnection(sc *db.ServerConn) (pgmo.ConnectionOptions, error) {
	if sc.IsEntra() {
		return pgmo.ConnectionOptions{}, output.NewError(output.CodeUnsupported,
			"pg_dump, pg_restore and pg_dumpall are not run over a Microsoft Entra sign-in", "Connect with a password.")
	}
	co, err := sc.Options(db.RoleExplorer)
	if err != nil {
		return co, output.NewError(output.CodeGeneralError, err.Error(), "")
	}
	return co, nil
}

// toolError is a client tool's failed run. Its messages are untranslated
// (dump runs the tools in the C locale), so the server's refusal is matched.
func toolError(err error) error {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "permission denied for table pg_authid"):
		return output.NewError(output.CodePermissionDenied, msg, "Add --no-role-passwords, or connect as a superuser.")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return output.NewError(output.CodeGeneralError, msg, "")
	case strings.Contains(msg, "permission denied"), strings.Contains(msg, "must be owner of"):
		return output.NewError(output.CodePermissionDenied, msg,
			"The role lacks a privilege the run needs: the message names the object. A dump needs to read every "+
				"object it holds (pg_read_all_data, or a superuser).")
	}
	return output.NewError(output.CodeGeneralError, msg, "")
}

func (d Deps) maintBackup(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	o, err := backupRequest(inv)
	if err != nil {
		return nil, d.confirmRefusal(inv, err)
	}
	res := &output.Result{}
	cfg, profile, err := d.gate(inv, res)
	if err != nil {
		return res, err
	}
	_, sc, err := d.dial(ctx, inv, cfg, profile, false, res)
	if err != nil {
		return res, err
	}
	defer sc.Close()
	dbase, err := namedDatabase(ctx, sc.Server, inv.Args[0], res)
	if err != nil {
		return res, err
	}
	o.Encoding = dbase.Encoding
	now := backupNow()
	if o.Path == "" {
		o.Path = backupFileName(dbase.Name, o, now)
	}
	if o.Path, err = filepath.Abs(o.Path); err != nil {
		return res, output.NewError(output.CodeGeneralError, err.Error(), "")
	}
	exists, err := dump.CheckDestination(o)
	if err != nil {
		return res, usageError(err.Error(), "")
	}
	// The directory format takes only an empty folder, so nothing is lost.
	if exists && o.Format != dump.FormatDirectory && !inv.Values[optInit].(bool) {
		return res, usageError(o.Path+" already exists",
			"Write to another file, or add --init --confirm "+dbase.Name+" to overwrite it.")
	}
	co, err := toolConnection(sc)
	if err != nil {
		return res, err
	}
	client, err := d.findTool(ctx, dump.PgDump, cfg)
	if err != nil {
		return res, err
	}
	if err := client.CheckServer(sc.Server.Version()); err != nil {
		return res, output.NewError(output.CodeUnsupported, err.Error(), "")
	}
	command, err := client.CommandLine(co, dbase.Name, o)
	if err != nil {
		return res, usageError(err.Error(), "")
	}
	contents := inv.Values[optContents].(string)
	res.Fields = []output.Field{
		{Key: "database", Value: dbase.Name},
		{Key: "to", Value: o.Path},
		{Key: "format", Value: o.Format.String()},
		{Key: "contents", Value: contents},
		{Key: "client", Value: client.String()},
		{Key: "dryRun", Value: boolText(dryRun(inv))},
	}
	if dryRun(inv) {
		res.Fields = append(res.Fields, output.Field{Key: "command", Value: command, Verbatim: true})
		return res, nil
	}

	o.Progress = func(line string) { log.Printf("maint backup: %s", line) }
	sc.ProbeSystemID(ctx)
	cluster := sc.Cluster()
	record := config.BackupRecord{Server: cluster.Key, SystemID: cluster.SystemID, ServerLabel: sc.Address(), Database: dbase.Name,
		User: sc.User(), Kind: config.BackupKindDatabase, Format: o.Format.String(), Path: o.Path,
		Client: client.String(), Started: now}
	for _, c := range dumpContents {
		if c.name == contents {
			record.Contents = c.history
		}
	}
	// Before the dump, so that a failed one says it too.
	if o.HasExcludes() {
		unmatched, err := d.Tools.Unmatched(client, ctx, co, dbase.Name, o)
		if err != nil {
			return res, toolError(err)
		}
		res.Warnings = append(res.Warnings, unmatched...)
	}
	r, err := d.Tools.Dump(client, ctx, co, sc.Server.Version(), dbase.Name, o)
	if err != nil {
		return res, toolError(err)
	}
	res.Warnings = append(res.Warnings, r.Warnings...)
	record.Finished, record.Bytes = backupNow(), r.Bytes
	recordBackup(res, record)
	res.Fields = append(res.Fields, output.Field{Key: "sizeBytes", Value: strconv.FormatInt(r.Bytes, 10)},
		output.Field{Key: "start", Value: record.Started.Format(time.RFC3339)},
		output.Field{Key: "finish", Value: record.Finished.Format(time.RFC3339)})
	return res, nil
}

// --- maint backup-history -----------------------------------------------------

func (d Deps) maintBackupHistory(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	name, _, err := nameOrAll(inv)
	if err != nil {
		return nil, err
	}
	last, top := inv.Values[optLast].(bool), inv.Values[optTop].(int)
	switch {
	case last && inv.Given[optTop]:
		return nil, usageError("--top is not for --last", "--last answers one row per database: leave --top out.")
	case top < 1:
		return nil, usageError(fmt.Sprintf("--top: %d is not a number of rows", top), "Give 1 or more.")
	}
	var since time.Time
	if inv.Given[optSince] {
		s := inv.Values[optSince].(string)
		if since, _, err = parseSince(s, time.Local); err != nil {
			return nil, usageError(fmt.Sprintf("--since %q is not a date", s),
				"Give YYYY-MM-DD, YYYY-MM-DDTHH:MM or YYYY-MM-DDTHH:MM:SS, in this machine's time zone, or add a zone (Z, +01:00).")
		}
	}
	res := &output.Result{}
	sc, err := d.connectServer(ctx, inv, res)
	if err != nil {
		return res, err
	}
	defer sc.Close()

	sc.ProbeSystemID(ctx)
	cluster := sc.Cluster()
	records := slices.DeleteFunc(config.Backups().All(), func(r config.BackupRecord) bool {
		return !r.Of(cluster) || (name != "" && r.Database != name) || r.Started.Before(since)
	})
	// No history: say whether the database exists at all. One dropped since
	// keeps its history.
	if name != "" && len(records) == 0 {
		if _, err := namedDatabase(ctx, sc.Server, name, res); err != nil {
			return res, err
		}
	}

	set := output.Set{Name: "backups", Columns: historyColumns()}
	if last {
		names := []string{name}
		if name == "" {
			dbs, err := sc.Server.Databases(ctx, pgmo.ObjectFilter{})
			if err != nil {
				return res, readError(err)
			}
			names = names[:0]
			for _, x := range dbs {
				if !x.IsTemplate && x.AllowConnections {
					names = append(names, x.Name)
				}
			}
		}
		var never []string
		for _, n := range names {
			i := slices.IndexFunc(records, func(r config.BackupRecord) bool {
				return r.Kind == config.BackupKindDatabase && r.Database == n
			})
			if i < 0 {
				never = append(never, n)
				row := make([]*string, len(set.Columns))
				row[0], row[1] = ptr(n), ptr(config.BackupKindDatabase)
				set.Rows = append(set.Rows, row)
				continue
			}
			set.Rows = append(set.Rows, historyRow(records[i]))
		}
		if len(never) > 0 {
			res.Warnings = append(res.Warnings, "The backup history holds no backup of "+strings.Join(never, ", ")+".")
		}
	} else {
		for _, r := range records {
			set.Rows = append(set.Rows, historyRow(r))
		}
		if len(set.Rows) > top {
			set.Rows, set.Truncated = set.Rows[:top], true
		}
	}
	set.TotalRowCount = len(set.Rows)
	res.Sets = []output.Set{set}
	return res, nil
}

func historyColumns() []output.Column {
	return []output.Column{
		{Name: "database", Type: "text", Nullable: true}, {Name: "kind", Type: "text"},
		{Name: "format", Type: "text", Nullable: true}, {Name: "contents", Type: "text", Nullable: true},
		{Name: "start", Type: "timestamptz", Nullable: true}, {Name: "finish", Type: "timestamptz", Nullable: true},
		{Name: "size_bytes", Type: "int8", Nullable: true}, {Name: "path", Type: "text", Nullable: true},
		{Name: "exists", Type: "bool", Nullable: true}, {Name: "client", Type: "text", Nullable: true},
		{Name: "user", Type: "text", Nullable: true}, {Name: "server", Type: "text", Nullable: true},
	}
}

// historyRow is r's row, in historyColumns' order.
func historyRow(r config.BackupRecord) []*string {
	_, err := os.Stat(r.Path)
	return []*string{orNull(r.Database), ptr(r.Kind), ptr(r.Format), orNull(r.Contents),
		timeCell(r.Started), timeCell(r.Finished), int64Cell(r.Bytes), ptr(r.Path), boolCell(err == nil),
		orNull(r.Client), orNull(r.User), orNull(r.ServerLabel)}
}
