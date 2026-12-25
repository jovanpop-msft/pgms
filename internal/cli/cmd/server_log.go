package cmd

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/spec"
	"github.com/radix29/pgms/internal/serverlog"
)

// server_log.go is gossms's server log over pgmo's server log reader (P6.4):
// xp_readerrorlog searched on the server; pg_read_binary_file returns bytes,
// so a file is read and parsed here and the filters apply here, as the
// Server Log viewer's Filter does (docs/decisions.md § Server Log viewer).
// gossms's --agent (the Agent's log) has no counterpart; --log-format picks
// among the files the collector writes the same entries to.

// The server log options (D7).
const (
	optLines     = "lines"
	optSearch    = "search"
	optSince     = "since"
	optArchive   = "archive"
	optLogFormat = "log-format"
)

// defaultLines is --lines' default.
const defaultLines = 100

// sinceLayouts are the forms --since takes; a zone (Z, +01:00) may follow
// any but the date alone. A space may stand for the T.
var sinceLayouts = []string{"2006-01-02T15:04", "2006-01-02T15:04:05", "2006-01-02T15:04:05.999999999"}

// logTimeLayout is an entry's time as the set shows it: in log_timezone, as
// the file writes it, to the millisecond, with its offset.
const logTimeLayout = "2006-01-02 15:04:05.000Z07:00"

func serverLogCommand(d Deps) *spec.Command {
	return &spec.Command{
		Path:    []string{"server", "log"},
		Summary: "Show the server log's latest entries, filtered by text and time",
		Description: "One row per log entry, oldest first, read from the logging collector's files " +
			"(pg_read_binary_file) and parsed here: time (in log_timezone, with its offset), severity, sqlstate, " +
			"pid, user, database, application, message, detail, hint, context, statement — NULL where the entry " +
			"has none (the stderr format has only what log_line_prefix writes). --search keeps the entries " +
			"holding the text, ignoring case, in the severity, SQLSTATE, a message, the statement, the role, " +
			"database, application, process type or PID; given several times, all must match. --since keeps the " +
			"entries from that moment on, YYYY-MM-DD[THH:MM[:SS]], read in log_timezone unless a zone follows " +
			"(Z, +01:00). --lines keeps the last that many matching entries (default 100, 0 for every one). " +
			"--log-format picks the files (stderr, csvlog, jsonlog; default the richest written now: csvlog, " +
			"then jsonlog, then stderr) and --archive the file: 0 (the default) the one written now, 1 the one " +
			"before it, and so on, one file per run. Only the last 16 MB of a file is read; a warning says when " +
			"the file is longer. The record names the file read. Without the logging collector the log goes " +
			"where SQL cannot read it: exit 11. Listing the log directory needs a superuser or pg_monitor " +
			"(before 17, naming the current file too), and reading a file a superuser or EXECUTE on " +
			"pg_read_binary_file and pg_stat_file: without them, exit 9. A file that does not exist is exit 8.",
		Options: append(ConnectOptions(),
			spec.Option{Name: optLines, Type: spec.TypeInt, Default: strconv.Itoa(defaultLines),
				Help: "Keep the last this many matching entries; 0 for every one"},
			spec.Option{Name: optSearch, Type: spec.TypeRepeat,
				Help: "Only entries holding this text (ignoring case); repeat it and all must match"},
			spec.Option{Name: optSince, Type: spec.TypeString,
				Help: "Only entries from this time on: YYYY-MM-DD[THH:MM[:SS]], in log_timezone unless a zone follows"},
			spec.Option{Name: optArchive, Type: spec.TypeInt, Default: "0",
				Help: "Read this file of the format: 0 the one written now, 1 the one before it, and so on"},
			spec.Option{Name: optLogFormat, Type: spec.TypeEnum,
				Enum: []string{pgmo.LogStderr.String(), pgmo.LogCSV.String(), pgmo.LogJSON.String()},
				Help: "The files to read; default the richest written now (csvlog, jsonlog, stderr)"},
		),
		Class: spec.ClassRead,
		Run:   d.serverLog,
		Examples: []string{
			"pgms server log --lines 50 -p dev",
			"pgms server log --search error --search orders --since 2026-12-01 -p dev",
			"pgms server log --log-format stderr --archive 1 --lines 0 -p dev -o json",
		},
	}
}

// logRequest is server log's options, checked before connecting. Since is
// the --since text, read in log_timezone once that is known; SinceAt is its
// moment already when it carries its own zone.
type logRequest struct {
	Lines, Archive int
	Searches       []string // lowered
	Since          string
	SinceAt        time.Time // set when Since has a zone
	Format         pgmo.LogFormat
	FormatSet      bool
}

func readLogRequest(inv *spec.Invocation) (logRequest, error) {
	r := logRequest{Lines: inv.Values[optLines].(int), Archive: inv.Values[optArchive].(int)}
	if r.Lines < 0 {
		return r, usageError(fmt.Sprintf("--lines: %d is negative", r.Lines),
			"Give the number of entries to keep, or --lines 0 for every one.")
	}
	if r.Archive < 0 {
		return r, usageError(fmt.Sprintf("--archive: %d is negative", r.Archive),
			"0 is the file written now, 1 the one before it, and so on.")
	}
	searches, _ := inv.Values[optSearch].([]string)
	for _, s := range searches {
		if strings.TrimSpace(s) == "" {
			return r, usageError("--search is empty", "Give the text to look for, or leave --search out.")
		}
		r.Searches = append(r.Searches, strings.ToLower(s))
	}
	if name, _ := inv.Values[optLogFormat].(string); name != "" {
		for _, f := range []pgmo.LogFormat{pgmo.LogStderr, pgmo.LogCSV, pgmo.LogJSON} {
			if f.String() == name {
				r.Format, r.FormatSet = f, true
			}
		}
	}
	if since, _ := inv.Values[optSince].(string); since != "" {
		t, zoned, err := parseSince(since, time.UTC)
		if err != nil {
			return r, err
		}
		r.Since = since
		if zoned {
			r.SinceAt = t
		}
	}
	return r, nil
}

// parseSince is --since: with a zone, that moment; without one, the wall
// clock in loc (zoned false). The date alone is its midnight.
func parseSince(s string, loc *time.Location) (t time.Time, zoned bool, err error) {
	if len(s) > len("2006-01-02") && s[len("2006-01-02")] == ' ' {
		s = s[:len("2006-01-02")] + "T" + s[len("2006-01-02")+1:]
	}
	if t, err := time.ParseInLocation("2006-01-02", s, loc); err == nil {
		return t, false, nil
	}
	for _, layout := range sinceLayouts {
		if t, err := time.Parse(layout+"Z07:00", s); err == nil {
			return t, true, nil
		}
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, false, nil
		}
	}
	return time.Time{}, false, usageError(fmt.Sprintf("--since %q is not a date", s),
		"Give YYYY-MM-DD, YYYY-MM-DDTHH:MM or YYYY-MM-DDTHH:MM:SS, in log_timezone, or add a zone (Z, +01:00).")
}

// since is the request's --since resolved in log_timezone; zero for none.
func (r logRequest) since(info *pgmo.ServerLog) (time.Time, error) {
	if r.Since == "" || !r.SinceAt.IsZero() {
		return r.SinceAt, nil
	}
	loc, err := time.LoadLocation(info.TimeZone)
	if err != nil || info.TimeZone == "" {
		return time.Time{}, usageError(
			fmt.Sprintf("--since %q has no zone, and log_timezone %q is not known on this system", r.Since, info.TimeZone),
			"Add the zone to --since (Z, +01:00).")
	}
	t, _, err := parseSince(r.Since, loc)
	return t, err
}

func (d Deps) serverLog(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	r, err := readLogRequest(inv)
	if err != nil {
		return nil, err
	}
	res := &output.Result{}
	sc, err := d.connectServer(ctx, inv, res)
	if err != nil {
		return res, err
	}
	defer sc.Close()

	info, err := sc.Server.ServerLog(ctx)
	if err != nil {
		return res, readError(err)
	}
	if err := info.Available(); err != nil {
		return res, readError(err)
	}
	if err := logAccessError(info, r.Archive); err != nil {
		return res, err
	}
	since, err := r.since(info)
	if err != nil {
		return res, err
	}
	file, err := pickLogFile(ctx, sc.Server, info, &r)
	if err != nil {
		return res, err
	}
	tail, entries, err := serverlog.Read(ctx, info, file)
	if err != nil {
		return res, readError(err)
	}
	from, size := tail.From, tail.Size
	if from > 0 {
		res.Warnings = append(res.Warnings, fmt.Sprintf("Only the last %d of the file's %d bytes were read: "+
			"older entries are not shown.", size-from, size))
	}
	entries = filterLog(entries, r.Searches, since)
	matched := len(entries)
	if r.Lines > 0 && len(entries) > r.Lines {
		entries = entries[len(entries)-r.Lines:]
	}
	res.Fields = []output.Field{
		{Key: "file", Value: file.Name},
		{Key: "logFormat", Value: file.Format.String()},
		{Key: "current", Value: boolText(info.IsCurrent(file))},
		{Key: "fileSize", Value: strconv.FormatInt(size, 10)},
		{Key: "readFrom", Value: strconv.FormatInt(from, 10)},
		{Key: "logTimeZone", Value: info.TimeZone},
		{Key: "matched", Value: strconv.Itoa(matched)},
	}
	res.Sets = []output.Set{logSet(entries)}
	return res, nil
}

// logAccessError says why the role cannot read the log, before it tries:
// listing the directory (older files) needs superuser or pg_monitor; with
// neither, the current files can still be named from 17
// (pg_current_logfile); reading needs superuser or EXECUTE on the read
// functions.
func logAccessError(info *pgmo.ServerLog, archive int) error {
	const listHint = "Use a superuser, or a role granted pg_monitor."
	switch {
	case !info.CanList && !info.CanNameCurrent:
		return output.NewError(output.CodePermissionDenied,
			"listing the server log needs a superuser or pg_monitor (pg_ls_logdir)", listHint)
	case !info.CanList && archive > 0:
		return output.NewError(output.CodePermissionDenied,
			fmt.Sprintf("--archive %d: listing the older log files needs a superuser or pg_monitor (pg_ls_logdir)", archive),
			listHint+" The file written now (--archive 0) can be read without.")
	case !info.CanRead:
		return output.NewError(output.CodePermissionDenied,
			"reading the server log needs a superuser, or EXECUTE on pg_read_binary_file and pg_stat_file",
			"Use a superuser, or have EXECUTE on pg_catalog.pg_read_binary_file(text, bigint, bigint, boolean) and "+
				"pg_catalog.pg_stat_file(text, boolean) granted.")
	}
	return nil
}

// pickLogFile resolves the format and --archive to a file: the format's
// files with the one written now first, the rest newest first. It sets r's
// format when the caller gave none.
func pickLogFile(ctx context.Context, srv *pgmo.Server, info *pgmo.ServerLog, r *logRequest) (*pgmo.LogFile, error) {
	files := info.CurrentFiles()
	if info.CanList {
		listed, err := srv.LogFiles(ctx)
		if err != nil {
			return nil, readError(err)
		}
		files = listed
	}
	if !r.FormatSet {
		r.Format = info.PreferredFormat(files)
	}
	cur := info.CurrentFile(files, r.Format)
	if cur == nil {
		return nil, output.NewError(output.CodeNotFound,
			fmt.Sprintf("the log directory holds no %s file (log_destination = %q)", r.Format, info.Destination),
			"Name a format the server writes with --log-format: log_destination lists them.")
	}
	ordered := []*pgmo.LogFile{cur}
	for _, f := range files {
		if f.Format == r.Format && f != cur {
			ordered = append(ordered, f)
		}
	}
	if r.Archive >= len(ordered) {
		return nil, output.NewError(output.CodeNotFound,
			fmt.Sprintf("%s log archive %d does not exist", r.Format, r.Archive),
			fmt.Sprintf("The log directory holds %s files 0 to %d.", r.Format, len(ordered)-1))
	}
	return ordered[r.Archive], nil
}

// filterLog keeps the entries holding every search (lowered) and logged at
// or after since (zero: any time). A line the server did not format (a child
// process's) has no time and goes with the entry before it.
func filterLog(entries []*pgmo.LogEntry, searches []string, since time.Time) []*pgmo.LogEntry {
	var out []*pgmo.LogEntry
	var last time.Time
	for _, e := range entries {
		if !e.Time.IsZero() {
			last = e.Time
		}
		if !since.IsZero() && last.Before(since) {
			continue
		}
		if matchesAll(e, searches) {
			out = append(out, e)
		}
	}
	return out
}

// matchesAll reports whether every search appears in one of e's texts: the
// Server Log viewer's Filter fields.
func matchesAll(e *pgmo.LogEntry, searches []string) bool {
	texts := []string{e.Severity, e.SQLState, e.Message, e.Detail, e.Hint, e.Context,
		e.Statement, e.InternalQuery, e.User, e.Database, e.Application, e.BackendType}
	if e.PID != 0 {
		texts = append(texts, strconv.Itoa(e.PID))
	}
	for _, s := range searches {
		found := false
		for _, t := range texts {
			if strings.Contains(strings.ToLower(t), s) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// logSet is entries as server log's result set.
func logSet(entries []*pgmo.LogEntry) output.Set {
	text := func(name string) output.Column { return output.Column{Name: name, Type: "text", Nullable: true} }
	set := output.Set{Columns: []output.Column{
		{Name: "time", Type: "timestamptz", Nullable: true}, text("severity"), text("sqlstate"),
		{Name: "pid", Type: "int4", Nullable: true}, text("user"), text("database"), text("application"),
		text("message"), text("detail"), text("hint"), text("context"), text("statement"),
	}}
	for _, e := range entries {
		var at, pid *string
		if !e.Time.IsZero() {
			at = ptr(e.Time.Format(logTimeLayout))
		}
		if e.PID != 0 {
			pid = ptr(strconv.Itoa(e.PID))
		}
		set.Rows = append(set.Rows, []*string{at, orNull(e.Severity), orNull(e.SQLState), pid,
			orNull(e.User), orNull(e.Database), orNull(e.Application), orNull(e.Message), orNull(e.Detail),
			orNull(e.Hint), orNull(e.Context), orNull(e.Statement)})
	}
	set.TotalRowCount = len(set.Rows)
	return set
}
