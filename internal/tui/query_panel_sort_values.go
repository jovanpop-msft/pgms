package tui

import (
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// query_panel_sort_values.go reads the cells whose text order is not their
// value's into sort keys (query_panel_sort.go): dates and timestamps with a
// year of more than four digits or BC, intervals, addresses, WAL positions and
// row positions (ctid). Each orders as the server's ORDER BY does (checked on
// pg15 and pg18). A cell
// not in the form named, an interval of another IntervalStyle or a date of
// another DateStyle, is not read and sorts as text.

// Type OIDs of the columns sorted by value here, fixed across versions.
const (
	oidDate        = 1082
	oidTimestamp   = 1114
	oidTimestamptz = 1184
	oidInterval    = 1186
	oidCIDR        = 650
	oidInet        = 869
	oidLSN         = 3220
	oidTID         = 27
)

const secondsPerDay = 24 * 60 * 60

// instantSortKey reads an ISO date, timestamp or timestamptz cell into Unix
// seconds and nanoseconds: YYYY-MM-DD[ HH:MM:SS[.f…][±HH[:MM[:SS]]]][ BC],
// the year in as many digits as it takes. ±infinity is not read
// (newResultSortKey's caller ranks it).
func instantSortKey(cell string) (sec int64, nsec int, ok bool) {
	s, bc := strings.CutSuffix(cell, " BC")
	day, clock, hasClock := strings.Cut(s, " ")
	y, md, _ := strings.Cut(day, "-")
	year, err := strconv.Atoi(y)
	if err != nil || len(y) < 4 {
		return 0, 0, false
	}
	// A leap year in place of the cell's, so that Parse checks the month and
	// the day without a limit on the year.
	date, err := time.Parse("2006-01-02", "2000-"+md)
	if err != nil {
		return 0, 0, false
	}
	if bc {
		year = 1 - year
	}
	sec = time.Date(year, date.Month(), date.Day(), 0, 0, 0, 0, time.UTC).Unix()
	if !hasClock {
		return sec, 0, true
	}
	for _, layout := range clockLayouts {
		if t, err := time.Parse(layout, clock); err == nil {
			_, offset := t.Zone()
			return sec + int64(t.Hour()*3600+t.Minute()*60+t.Second()-offset), t.Nanosecond(), true
		}
	}
	return 0, 0, false
}

// clockLayouts are a timestamp cell's time of day: with the offset in hours,
// hours and minutes, or with seconds (LMT zones before 1900), or without one
// (timestamp). Parse reads any fraction after the seconds without one in the
// layout.
var clockLayouts = []string{"15:04:05-07", "15:04:05", "15:04:05-07:00", "15:04:05-07:00:00"}

// intervalSortKey reads an interval cell of IntervalStyle postgres
// ("1 year 2 mons -3 days +04:05:06.7") into days and the microseconds past
// them, a month being 30 days and a day 24 hours, as the server compares
// intervals.
func intervalSortKey(cell string) (days, usec int64, ok bool) {
	fields := strings.Fields(cell)
	if len(fields) == 0 {
		return 0, 0, false
	}
	for len(fields) >= 2 {
		n, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			return 0, 0, false
		}
		switch strings.TrimSuffix(fields[1], "s") {
		case "year":
			days += n * 360
		case "mon":
			days += n * 30
		case "day":
			days += n
		default:
			return 0, 0, false
		}
		fields = fields[2:]
	}
	if len(fields) == 1 {
		clock, neg := strings.CutPrefix(fields[0], "-")
		parts := strings.Split(strings.TrimPrefix(clock, "+"), ":")
		if len(parts) != 3 {
			return 0, 0, false
		}
		whole, frac, _ := strings.Cut(parts[2], ".")
		if len(frac) > 6 {
			return 0, 0, false
		}
		h, err1 := strconv.ParseUint(parts[0], 10, 32)
		m, err2 := strconv.ParseUint(parts[1], 10, 8)
		sec, err3 := strconv.ParseUint(whole, 10, 8)
		us, err4 := strconv.ParseUint(frac+"000000"[len(frac):], 10, 32)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			return 0, 0, false
		}
		usec = int64((h*3600+m*60+sec)*1e6 + us)
		if neg {
			usec = -usec
		}
	}
	const day = int64(secondsPerDay * 1e6)
	days += usec / day
	if usec %= day; usec < 0 {
		days, usec = days-1, usec+day
	}
	return days, usec, true
}

// inetSortKey reads an inet or cidr cell into bytes that order as the server
// compares them: IPv4 first, then the network, the shorter prefix first, then
// the whole address.
func inetSortKey(cell string) (string, bool) {
	addr, err := netip.ParseAddr(cell)
	var p netip.Prefix
	if err == nil {
		p = netip.PrefixFrom(addr, addr.BitLen())
	} else if p, err = netip.ParsePrefix(cell); err != nil {
		return "", false
	}
	key := append([]byte{byte(p.Addr().BitLen())}, p.Masked().Addr().AsSlice()...)
	key = append(key, byte(p.Bits()))
	return string(append(key, p.Addr().AsSlice()...)), true
}

// lsnSortKey reads a pg_lsn cell, its halves in hexadecimal without leading
// zeros ("16/B374D848"). Each half fits an int64.
func lsnSortKey(cell string) (hi, lo int64, ok bool) {
	h, l, _ := strings.Cut(cell, "/")
	a, err1 := strconv.ParseUint(h, 16, 32)
	b, err2 := strconv.ParseUint(l, 16, 32)
	return int64(a), int64(b), err1 == nil && err2 == nil
}

// tidSortKey reads a tid cell, a row's block and its item in it: "(12,3)".
func tidSortKey(cell string) (block, item int64, ok bool) {
	s, opened := strings.CutPrefix(cell, "(")
	s, closed := strings.CutSuffix(s, ")")
	b, i, _ := strings.Cut(s, ",")
	n, err1 := strconv.ParseUint(b, 10, 32)
	m, err2 := strconv.ParseUint(i, 10, 16)
	return int64(n), int64(m), opened && closed && err1 == nil && err2 == nil
}
