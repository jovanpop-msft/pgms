package tui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"time"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/db"
)

// log_viewer_load.go is the read: which files the panel is pointed at, the
// concurrent read of each, Follow's step, and the rotation that starts new
// files. Rows are shaped for the grid in log_viewer_rows.go.

// ShowFormat points the panel at the current file of format and reads it:
// the Format selector's action. Files of two formats hold the same entries,
// so a format change lands on its current file.
func (lv *LogViewer) ShowFormat(format pgmo.LogFormat) {
	lv.format, lv.formatSet = format, true
	lv.ShowFiles(nil)
}

// ShowFiles points the panel at a set of files of the format on screen, by
// name, and reads them; nil is the current file. Follow stays on only while
// the set holds the current file: it reads what is being written.
func (lv *LogViewer) ShowFiles(names []string) {
	lv.sel = slices.Clone(names)
	// Newest first, as the listing orders them: the merge order breaks a
	// timestamp tie (sortLogRowsDesc), so a set ticked in arbitrary order
	// must be canonicalised or two files would merge differently by tick
	// order.
	slices.SortStableFunc(lv.sel, func(a, b string) int { return lv.fileRank(a) - lv.fileRank(b) })
	if lv.follow && len(lv.sel) > 0 && !slices.ContainsFunc(lv.sel, lv.isCurrentName) {
		lv.stopFollow()
	}
	lv.Details.Scroll = 0
	lv.Load()
}

// fileRank is a file's place in the listing, newest first; one not listed
// sorts first (a file the collector started since).
func (lv *LogViewer) fileRank(name string) int {
	return slices.IndexFunc(lv.files, func(f *pgmo.LogFile) bool { return f.Name == name })
}

// Refresh re-lists the log directory and re-reads the selection (F5 or the
// toolbar).
func (lv *LogViewer) Refresh() { lv.Load() }

// logRead is what one read brings back to the UI goroutine.
type logRead struct {
	info   *pgmo.ServerLog
	files  []*pgmo.LogFile
	format pgmo.LogFormat
	sel    []string
	rows   []logRow
	errs   []logFileError
	clips  []logClip
	tail   *logTail
	err    error // nothing could be read
}

// Load reads the selected files in the background and applies the merged
// result on the UI goroutine. The settings and the directory's listing ride
// along, so the selectors need no second round trip.
func (lv *LogViewer) Load() {
	if !isConnected(lv.conn) {
		lv.entries, lv.shown, lv.readErrs, lv.clips, lv.tail = nil, nil, nil, nil, nil
		lv.Grid.SetData(logGridColumns, nil)
		lv.setStatus(notConnectedMessage)
		return
	}
	// Begin supersedes and cancels whatever read or follow step is out; each
	// statement below gets its own logReadTimeout under it.
	ctx, seq := lv.read.Begin(lv.conn.Server.Context())
	lv.busy = true
	lv.tail, lv.deferred = nil, nil // a follow step's parser is the superseded read's
	lv.setStatus(fmt.Sprintf("Reading %s...", lv.scopeLabel()))
	lv.refreshToolLabels()

	sc := lv.conn
	format, formatSet := lv.format, lv.formatSet
	sel := slices.Clone(lv.sel)
	// safegoRepair, not safego: busy is cleared in the callback below, which a
	// panic on the read goroutine never reaches, and the toolbar is gated on it.
	lv.app.safegoRepair("reading the server log", func() { lv.readPanicked(seq) }, func() {
		r := readServerLog(lv.app, ctx, sc, format, formatSet, sel)
		lv.app.postAndWake(func() {
			if !lv.read.Done(seq) {
				return
			}
			lv.applyRead(r)
		})
	})
}

// applyRead puts a finished read on screen. Only a read where nothing could
// be read is an error: with one of four files unreadable the grid holds the
// other three and the summary says how many landed.
func (lv *LogViewer) applyRead(r *logRead) {
	lv.busy = false
	if r.info != nil {
		lv.info = r.info
	}
	if r.err == nil || r.files != nil {
		lv.files = r.files
	}
	lv.format, lv.formatSet = r.format, true
	if r.err != nil || (len(r.errs) == len(r.sel) && len(r.errs) > 0) {
		lv.entries, lv.shown, lv.readErrs, lv.clips, lv.tail = nil, nil, nil, nil, nil
		err := r.err
		if err == nil {
			err = r.errs[0].err
		}
		lv.stopFollow()
		lv.refreshToolLabels()
		lv.Grid.SetError(displayError(err))
		return
	}
	lv.sel, lv.readErrs, lv.clips, lv.tail = r.sel, r.errs, r.clips, r.tail
	lv.entries = sortLogRowsDesc(r.rows)
	lv.keep, lv.dropped = max(logFollowKeep, len(lv.entries)), 0
	// Follow's state first: the summary applyFilter writes says it.
	switch {
	case lv.follow && lv.tail == nil:
		lv.stopFollow()
	case lv.follow:
		lv.followGen++
		lv.scheduleFollow()
	}
	lv.refreshToolLabels()
	lv.applyFilter() // resets Details.Scroll itself
}

// readServerLog is Load's goroutine: the settings, the listing, the format
// and selection resolved, and every selected file read.
func readServerLog(app *App, ctx context.Context, sc *db.ServerConn, format pgmo.LogFormat, formatSet bool, sel []string) *logRead {
	r := &logRead{format: format, sel: sel}
	stepCtx, cancel := context.WithTimeout(ctx, logReadTimeout)
	info, err := sc.Server.ServerLog(stepCtx)
	cancel()
	if err == nil {
		err = info.Available()
	}
	if err == nil {
		err = logAccessError(info)
	}
	r.info = info
	if err != nil {
		r.err = err
		return r
	}
	if info.CanList {
		stepCtx, cancel := context.WithTimeout(ctx, logReadTimeout)
		r.files, err = sc.Server.LogFiles(stepCtx)
		cancel()
		if err != nil {
			r.err = err
			return r
		}
	} else {
		// pg_monitor before 17, or EXECUTE granted on the read functions
		// alone: the current files are what can be named.
		r.files = info.CurrentFiles()
	}
	if !formatSet {
		r.format = info.PreferredFormat(r.files)
	}
	if len(r.sel) == 0 {
		cur := info.CurrentFile(r.files, r.format)
		if cur == nil {
			r.err = fmt.Errorf("the log directory holds no %s file (log_destination = %q)", r.format, info.Destination)
			return r
		}
		r.sel = []string{cur.Name}
	}
	files := slicex.Map(r.sel, func(name string) *pgmo.LogFile { return logFileNamed(r.files, name) })
	r.rows, r.errs, r.clips, r.tail = readLogFiles(app, ctx, info, files, r.sel)
	// Follow continues the newest file selected (sel is newest first), and
	// only while the collector writes it.
	if r.tail != nil && !info.IsCurrent(files[0]) {
		r.tail = nil
	}
	return r
}

// logAccessError says why the role cannot read the log at all, before it
// tries: pg_ls_logdir needs superuser or pg_monitor, and with neither the
// current files can still be named from 17 (pg_current_logfile).
func logAccessError(info *pgmo.ServerLog) error {
	switch {
	case !info.CanList && !info.CanNameCurrent:
		return errors.New("listing the server log needs SUPERUSER or pg_monitor (pg_ls_logdir)")
	case !info.CanRead:
		return errors.New("reading the server log needs SUPERUSER, or EXECUTE on pg_read_binary_file and pg_stat_file")
	}
	return nil
}

// isCurrentName is ServerLog.IsCurrent for a listed file's name.
func (lv *LogViewer) isCurrentName(name string) bool {
	return lv.info != nil && lv.info.IsCurrent(logFileNamed(lv.files, name))
}

// logFileNamed is the listed file called name, or nil.
func logFileNamed(files []*pgmo.LogFile, name string) *pgmo.LogFile {
	for _, f := range files {
		if f.Name == name {
			return f
		}
	}
	return nil
}

// errLogFileGone is a selected file the listing no longer holds: removed
// since it was chosen.
var errLogFileGone = errors.New("no longer in the log directory")

// errLogFileNotRead is readLogFiles' seed for a file whose read never
// finished: it panicked, fanOut recovered it, leaving the seed.
var errLogFileNotRead = errors.New("the read did not finish")

// readLogFiles reads every file and returns the rows in selection order with
// whichever failed, the ones read from past their start, and the tail of the
// first file, the newest (the only one Follow continues). It runs on the read goroutine;
// results go into slices indexed by file, not appended as they finish, so the
// merge order is the selection's however reads interleave.
func readLogFiles(app *App, ctx context.Context, info *pgmo.ServerLog, files []*pgmo.LogFile, names []string) ([]logRow, []logFileError, []logClip, *logTail) {
	per := make([][]logRow, len(files))
	errs := make([]error, len(files))
	clips := make([]*logClip, len(files))
	tails := make([]*logTail, len(files))
	for i := range errs {
		errs[i] = errLogFileNotRead
	}
	app.fanOut(len(files), "reading a server log file", func(i int) {
		if files[i] == nil {
			errs[i] = errLogFileGone
			return
		}
		readCtx, cancel := context.WithTimeout(ctx, logReadTimeout)
		defer cancel()
		t, rows, clip, err := readLogFile(readCtx, info, files[i])
		if err != nil {
			errs[i] = err
			return
		}
		per[i], clips[i], tails[i], errs[i] = rows, clip, t, nil
	}, nil)

	var out []logRow
	var failed []logFileError
	var clipped []logClip
	for i := range files {
		if errs[i] != nil {
			failed = append(failed, logFileError{file: names[i], err: errs[i]})
			continue
		}
		out = append(out, per[i]...)
		if clips[i] != nil {
			clipped = append(clipped, *clips[i])
		}
	}
	return out, failed, clipped, tails[0]
}

// readLogFile reads one file — its last logReadLimit bytes — and returns
// the tail Follow would continue from. A file the collector no longer
// writes is complete, so what the parser holds is flushed; the current one's
// only at a line's end (logTail).
func readLogFile(ctx context.Context, info *pgmo.ServerLog, f *pgmo.LogFile) (*logTail, []logRow, *logClip, error) {
	p, err := info.Parser(f.Format)
	if err != nil {
		return nil, nil, nil, err
	}
	c, err := f.Read(ctx, -logReadLimit, logReadChunk)
	if err != nil {
		return nil, nil, nil, err
	}
	var clip *logClip
	if c.Offset > 0 {
		p.Reset(c.Offset) // resynchronises on the first whole entry
		clip = &logClip{file: f.Name, size: c.FileSize}
	}
	t := &logTail{file: f, parser: p, atEOL: true}
	rows, err := t.readFrom(ctx, c, !info.IsCurrent(f))
	return t, rows, clip, err
}

// readFrom feeds the parser chunk c and every chunk after it up to the end of
// the file as it stands, and returns the rows completed. finished flushes
// what the parser holds whatever the last byte (the file is complete).
func (t *logTail) readFrom(ctx context.Context, c *pgmo.LogChunk, finished bool) ([]logRow, error) {
	var entries []*pgmo.LogEntry
	for {
		if len(c.Data) > 0 {
			entries = append(entries, t.parser.Feed(c.Data)...)
			t.atEOL = c.Data[len(c.Data)-1] == '\n'
		}
		if len(c.Data) == 0 || c.End() >= c.FileSize {
			break
		}
		var err error
		if c, err = t.file.Read(ctx, c.End(), logReadChunk); err != nil {
			return t.rows(entries), err
		}
	}
	if finished || t.atEOL {
		entries = append(entries, t.parser.Flush()...)
	}
	return t.rows(entries), nil
}

// rows wraps entries of t's file as grid rows, in file order, giving a line
// the server did not format the time of the entry before it.
func (t *logTail) rows(entries []*pgmo.LogEntry) []logRow {
	out := make([]logRow, 0, len(entries))
	for _, e := range entries {
		at := e.Time
		if at.IsZero() {
			at = t.last
		} else {
			t.last = at
		}
		out = append(out, logRow{entry: e, file: t.file.Name, at: at})
	}
	return out
}

// readPanicked releases the busy latch after a panic on the read goroutine.
// Guarded by seq like the normal completion.
func (lv *LogViewer) readPanicked(seq int) {
	if !lv.read.Done(seq) {
		return
	}
	lv.busy = false
	lv.stopFollow()
	lv.refreshToolLabels()
	lv.setStatus("Read stopped unexpectedly — see the log for details")
}

// setFollow turns Follow on or off. On, the selection becomes the current
// file if it is not already, read afresh; then each logFollowInterval reads
// what the collector wrote since.
func (lv *LogViewer) setFollow(on bool) {
	if on == lv.follow {
		return
	}
	lv.followGen++
	lv.follow = on
	if !on {
		lv.setStatus(lv.summary())
		return
	}
	if lv.tail == nil {
		lv.ShowFiles(nil) // the current file; applyRead starts the steps
		return
	}
	lv.setStatus(lv.summary())
	lv.followStep()
}

// stopFollow ends Follow where it cannot go on (a failed read, a file that is
// not the current one).
func (lv *LogViewer) stopFollow() {
	lv.follow = false
	lv.followGen++
}

// scheduleFollow posts the next follow step logFollowInterval from now; a
// generation change (Follow off, another read, Close) drops it.
func (lv *LogViewer) scheduleFollow() {
	gen := lv.followGen
	time.AfterFunc(logFollowInterval, func() {
		lv.app.postAndWake(func() {
			if gen != lv.followGen || !lv.follow || lv.closed {
				return
			}
			if lv.busy || lv.tail == nil || !isConnected(lv.conn) {
				lv.scheduleFollow() // a read or a rotation is out: try again later
				return
			}
			lv.followStep()
		})
	})
}

// logFollow is what one follow step brings back.
type logFollow struct {
	rows      []logRow
	tail      *logTail
	info      *pgmo.ServerLog
	files     []*pgmo.LogFile // re-listed after a rotation, else nil
	truncated string          // the file shrank and was read again from its start
	rotated   string          // the collector's new current file, now followed
	clip      *logClip
	err       error
}

// followStep reads what the collector wrote since the last read. The tail is
// the goroutine's until the step applies; a read started meanwhile (Refresh)
// supersedes the step, which then changes nothing. It is not busy: the
// toolbar stays live while following.
func (lv *LogViewer) followStep() {
	ctx, seq := lv.read.Begin(lv.conn.Server.Context())
	t := lv.tail
	lv.tail = nil
	sc := lv.conn
	lv.app.safegoRepair("following the server log", func() {
		if lv.read.Done(seq) {
			lv.stopFollow()
			lv.setStatus("Follow stopped unexpectedly — see the log for details")
		}
	}, func() {
		stepCtx, cancel := context.WithTimeout(ctx, logReadTimeout)
		defer cancel()
		r := followLog(stepCtx, sc, t)
		lv.app.postAndWake(func() {
			if !lv.read.Done(seq) {
				return
			}
			lv.receiveFollow(r)
		})
	})
}

// followLog is followStep's goroutine. A file smaller than where the tail
// stands was truncated (log_truncate_on_rotation reusing a name) and is read
// again from its start; a current file other than the tail's means the
// collector rotated: the old file is finished and the new one read from its
// start.
func followLog(ctx context.Context, sc *db.ServerConn, t *logTail) *logFollow {
	r := &logFollow{tail: t}
	info, err := sc.Server.ServerLog(ctx)
	if err != nil {
		r.err = err
		return r
	}
	r.info = info
	c, err := t.file.Read(ctx, t.parser.Next(), logReadChunk)
	switch {
	case err != nil && !errors.Is(err, pgmo.ErrNotFound):
		r.err = err
		return r
	case err != nil:
		// Removed under us (log_truncate_on_rotation off, a cleanup): what was
		// read stays; the rotation check below moves on.
	case c.FileSize < t.parser.Next():
		r.truncated = t.file.Name
		nt, rows, clip, err := readLogFile(ctx, info, t.file)
		if err != nil {
			r.err = err
			return r
		}
		r.tail, r.rows, r.clip = nt, rows, clip
	default:
		if r.rows, err = t.readFrom(ctx, c, false); err != nil {
			r.err = err
			return r
		}
	}
	cur := info.Current[t.file.Format]
	if cur == "" || cur == t.file.Path || path.Base(cur) == t.file.Name {
		return r
	}
	r.rows = append(r.rows, r.tail.rows(r.tail.parser.Flush())...) // the old file is complete
	nf := sc.Server.LogFileRef(cur)
	nf.Current = true
	nt, rows, clip, err := readLogFile(ctx, info, nf)
	if err != nil {
		r.err = err
		return r
	}
	r.tail, r.rotated, r.clip = nt, nf.Name, clip
	r.rows = append(r.rows, rows...)
	if info.CanList {
		r.files, _ = sc.Server.LogFiles(ctx) // the old listing lacks the new file
	}
	return r
}

// receiveFollow installs a follow step, or holds it while a mouse gesture or the
// grid's popup is up: new rows end both (gossms 91a6135, 3ae4024). The event
// that ends them installs it (flushFollow); Follow's next step is scheduled
// only then.
func (lv *LogViewer) receiveFollow(r *logFollow) {
	if lv.held || lv.OverlayActive() {
		lv.deferred = r
		return
	}
	lv.deferred = nil
	lv.applyFollow(r)
}

// flushFollow offers a held follow step again.
func (lv *LogViewer) flushFollow() {
	if lv.deferred != nil {
		lv.receiveFollow(lv.deferred)
	}
}

// applyFollow merges a follow step's rows into the grid. The cursor stays on
// the entry it was on — or, on the newest, on the newest, which is what
// following is for.
func (lv *LogViewer) applyFollow(r *logFollow) {
	if r.err != nil {
		lv.stopFollow()
		lv.setStatus(fmt.Sprintf("Follow stopped: %v", displayError(r.err)))
		return
	}
	lv.tail, lv.info = r.tail, r.info
	if r.files != nil {
		lv.files = r.files
	}
	if r.truncated != "" {
		lv.entries = slices.DeleteFunc(lv.entries, func(row logRow) bool { return row.file == r.truncated })
		lv.clips = slices.DeleteFunc(lv.clips, func(c logClip) bool { return c.file == r.truncated })
	}
	if r.rotated != "" {
		lv.sel = append([]string{r.rotated}, lv.sel...)
	}
	if r.clip != nil {
		lv.clips = append(lv.clips, *r.clip)
	}
	if len(r.rows) > 0 || r.truncated != "" || r.rotated != "" {
		lv.entries = sortLogRowsDesc(append(lv.entries, r.rows...))
		if n := len(lv.entries) - lv.keep; n > 0 {
			clear(lv.entries[lv.keep:]) // release the rows, not only the length
			lv.entries = lv.entries[:lv.keep]
			lv.dropped += n
		}
		lv.refreshShown(r.truncated == "")
	}
	if lv.follow {
		lv.scheduleFollow()
	}
}

// rotate asks the collector to close its files and start new ones
// (pg_rotate_logfile), after confirming, then shows the new current file if
// the current one was on screen.
func (lv *LogViewer) rotate() {
	if !lv.app.requireConn(lv.conn) {
		return
	}
	sc := lv.conn
	// Latched before the question: busy stops a read starting under the
	// rotation, and the confirm dialog doesn't stop F5 reaching the panel.
	lv.busy = true
	lv.app.confirmDialog().ShowConfirm("Rotate Log", rotateLogMessage(sc.Address()), func(confirmed bool) {
		if !confirmed {
			lv.busy = false
			return
		}
		lv.app.runWithProgress(progressJob{
			title:   "Rotate Log",
			message: "Rotating the server log...",
			what:    "rotating the server log",
			sc:      sc,
		}, func(ctx context.Context, _ progressReport) error {
			return rotateServerLog(ctx, sc)
		}, func(err error, cancelled bool) {
			lv.busy = false
			switch {
			case cancelled:
				lv.app.setStatus("Rotating the server log cancelled")
			case err != nil:
				lv.setStatus(fmt.Sprintf("Rotate failed: %v", displayError(err)))
				return
			default:
				lv.app.setStatus("Server log rotated")
			}
			// Following, the next step finds the rotation itself and adds the
			// new file to what is on screen.
			if lv.follow {
				return
			}
			// The current file on screen is now the previous one: show the new
			// current file, as gossms's single-file view keeps "Current".
			if slices.ContainsFunc(lv.sel, lv.isCurrentName) {
				lv.sel = nil
			}
			lv.Refresh()
		})
	})
}

// rotateServerLog rotates and waits, briefly, for the collector to start its
// new files: pg_rotate_logfile only signals it, and the read after would
// otherwise list the old file as current.
func rotateServerLog(ctx context.Context, sc *db.ServerConn) error {
	before, err := sc.Server.ServerLog(ctx)
	if err != nil {
		return err
	}
	ok, err := sc.Server.RotateLogFile(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("the logging collector is not running, so there is nothing to rotate")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
		after, err := sc.Server.ServerLog(ctx)
		if err != nil {
			return err
		}
		if !maps.Equal(before.Current, after.Current) {
			return nil
		}
	}
	return nil // rotated; the collector may name its new files a moment later
}

// rotateLogMessage is the confirmation question for rotating the log.
func rotateLogMessage(server string) string {
	return fmt.Sprintf(
		"Close the current log files on %s and start new ones?\n\n"+
			"pg_rotate_logfile: the files written so far are kept, and removed only "+
			"as log_filename and log_truncate_on_rotation have the collector reuse names.",
		server)
}
