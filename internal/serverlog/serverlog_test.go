package serverlog

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgmotest"
)

const logPath = "log/postgresql.log"

// fakeLog serves *data as the stderr log file logPath, current or not.
func fakeLog(t *testing.T, data *string, current bool) (*pgmo.ServerLog, *pgmo.LogFile) {
	t.Helper()
	b, tx := uint32(pgtype.BoolOID), uint32(pgtype.TextOID)
	f := pgmotest.New(t)
	f.On("pg_catalog.pg_rotate_logfile()', 'EXECUTE'", func(pgmotest.Query) pgmotest.Result {
		return pgmotest.Result{Types: []uint32{b, tx, tx, tx, b, tx, tx, tx, b, b, b, b},
			Rows: [][]any{{true, "stderr", "log", "postgresql.log", false, "%m [%p] ", "UTC", "C", true, true, true, true}}}
	})
	f.On("SELECT ARRAY[", func(pgmotest.Query) pgmotest.Result {
		cur := "log/newer.log"
		if current {
			cur = logPath
		}
		return pgmotest.Result{Types: []uint32{pgtype.TextArrayOID}, Rows: [][]any{{[]string{cur, "", ""}}}}
	})
	f.On("pg_read_binary_file($1", func(q pgmotest.Query) pgmotest.Result {
		size, off, n := int64(len(*data)), q.Arg(1).(int64), q.Arg(2).(int64)
		if off < 0 {
			off = max(size+off, 0)
		}
		chunk := []byte{}
		if off < size {
			chunk = []byte((*data)[off:min(off+n, size)])
		}
		return pgmotest.Result{Types: []uint32{pgtype.Int8OID, pgtype.Int8OID, pgtype.ByteaOID}, Rows: [][]any{{size, off, chunk}}}
	})
	srv := f.Server()
	info, err := srv.ServerLog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return info, srv.LogFileRef(logPath)
}

func messages(es []*pgmo.LogEntry) []string {
	return slicex.Map(es, func(e *pgmo.LogEntry) string { return e.Message })
}

const (
	first  = "2026-12-11 09:00:00.000 UTC [1] LOG:  first\n"
	second = "2026-12-11 09:00:01.000 UTC [1] LOG:  second one\n"
)

// The current file's last entry is held back while its line is unfinished, and
// Follow gives it whole; a file no longer written is read to its last byte.
func TestReadHoldsBackAnUnfinishedEntry(t *testing.T) {
	cut := len(second) - 5
	data := first + second[:cut]
	info, f := fakeLog(t, &data, true)
	tail, got, err := Read(context.Background(), info, f)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(messages(got), func(m string) bool { return strings.HasPrefix(m, "second") }) {
		t.Fatalf("an entry still being written was shown: %q", messages(got))
	}
	data += second[cut:]
	more, truncated, err := tail.Follow(context.Background())
	if err != nil || truncated {
		t.Fatal(truncated, err)
	}
	if all := messages(append(got, more...)); !slices.Equal(all, []string{"first", "second one"}) {
		t.Errorf("after the line's end: %q", all)
	}

	data = first + second[:cut]
	info, f = fakeLog(t, &data, false)
	if _, got, err = Read(context.Background(), info, f); err != nil || len(got) != 2 {
		t.Errorf("a finished file: %q, %v; want both entries", messages(got), err)
	}
}

func TestReadStartsAtTheLimitAndFollowSeesTruncation(t *testing.T) {
	data := strings.Repeat(first, ReadLimit/len(first)+10)
	info, f := fakeLog(t, &data, true)
	tail, got, err := Read(context.Background(), info, f)
	if err != nil {
		t.Fatal(err)
	}
	if tail.Size != int64(len(data)) || tail.From != tail.Size-ReadLimit {
		t.Errorf("From %d, Size %d of %d bytes", tail.From, tail.Size, len(data))
	}
	if len(got) == 0 || got[0].Message != "first" {
		t.Errorf("%d entries, the first not whole", len(got))
	}
	data = first
	if _, truncated, err := tail.Follow(context.Background()); err != nil || !truncated {
		t.Errorf("a shrunk file: truncated %v, %v", truncated, err)
	}
}
