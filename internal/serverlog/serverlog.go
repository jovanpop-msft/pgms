// Package serverlog reads a server log file's entries through pgmo, for the
// Server Log viewer and `pgms server log`, so both show the same ones.
package serverlog

import (
	"context"

	"github.com/radix29/pgmo"
)

// readChunk is one pg_read_binary_file call's length, and ReadLimit how much
// of one file is read: its last ReadLimit bytes, the parser resynchronising
// on the first whole entry. log_rotation_size defaults to 10 MB, so a file
// the collector rotates by size is read whole.
const (
	readChunk = 1 << 20
	ReadLimit = 16 << 20
)

// Tail is where a read of a file stopped: the parser it left, which holds a
// partial line or a stderr entry still taking continuation lines, and whether
// the bytes fed so far ended at a line's end (only then may an entry it holds
// be flushed: the collector writes an entry whole, so at a line's end no
// continuation line is still to come).
type Tail struct {
	file   *pgmo.LogFile
	parser *pgmo.LogParser
	atEOL  bool

	// From is where the first read began, 0 for the whole file, and Size the
	// file's size then.
	From, Size int64
}

// Read reads f's last ReadLimit bytes: its entries in file order, and the tail
// Follow continues from. A file the collector no longer writes is complete, so
// what the parser holds is flushed; the current one's only at a line's end,
// the rest being an entry still being written.
func Read(ctx context.Context, info *pgmo.ServerLog, f *pgmo.LogFile) (*Tail, []*pgmo.LogEntry, error) {
	p, err := info.Parser(f.Format)
	if err != nil {
		return nil, nil, err
	}
	c, err := f.Read(ctx, -ReadLimit, readChunk)
	if err != nil {
		return nil, nil, err
	}
	if c.Offset > 0 {
		p.Reset(c.Offset) // resynchronises on the first whole entry
	}
	t := &Tail{file: f, parser: p, atEOL: true, From: c.Offset, Size: c.FileSize}
	entries, err := t.feed(ctx, c, !info.IsCurrent(f))
	if err != nil {
		return nil, nil, err
	}
	return t, entries, nil
}

// Follow reads what was written since the last read. truncated reports a file
// now shorter than where the tail stands (log_truncate_on_rotation reusing a
// name): nothing is read, and Read starts it again. On an error entries holds
// what was read before it.
func (t *Tail) Follow(ctx context.Context) (entries []*pgmo.LogEntry, truncated bool, err error) {
	c, err := t.file.Read(ctx, t.parser.Next(), readChunk)
	if err != nil {
		return nil, false, err
	}
	if c.FileSize < t.parser.Next() {
		return nil, true, nil
	}
	entries, err = t.feed(ctx, c, false)
	return entries, false, err
}

// Finish is what the parser still holds, once the file is complete.
func (t *Tail) Finish() []*pgmo.LogEntry { return t.parser.Flush() }

// feed gives the parser chunk c and every chunk after it up to the end of the
// file as it stands, and returns the entries completed. finished flushes what
// the parser holds whatever the last byte (the file is complete).
func (t *Tail) feed(ctx context.Context, c *pgmo.LogChunk, finished bool) ([]*pgmo.LogEntry, error) {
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
		if c, err = t.file.Read(ctx, c.End(), readChunk); err != nil {
			return entries, err
		}
	}
	if finished || t.atEOL {
		entries = append(entries, t.parser.Flush()...)
	}
	return entries, nil
}
