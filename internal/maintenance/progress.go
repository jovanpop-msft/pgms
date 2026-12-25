package maintenance

// progress.go words what pg_stat_progress_* says of a run's command as one
// sentence for a progress dialog: what is being done, to which relation,
// the phase, and how far through the phase's work it is where the view
// counts it — and that the command is waiting for a lock, which no view
// counts but which is the usual reason a maintenance command seems stuck.
// Each view's row is worded by its …Step function, which the Activity
// Monitor's Progress tab shares for every command in progress.

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
)

// Doing is the op as the progress dialog first words it, before any
// progress is read: "Vacuuming app.t...", `Reindexing database "app"...`.
func Doing(o Op) string {
	return doingVerb(o) + " " + targetWords(o) + "..."
}

// doingVerb is the op's -ing verb.
func doingVerb(o Op) string {
	switch o.Command {
	case Vacuum:
		if o.Full {
			return "Vacuuming (full)"
		}
		return "Vacuuming"
	case Analyze:
		return "Analyzing"
	case Reindex:
		return "Reindexing"
	case Cluster:
		return "Clustering"
	case Refresh:
		return "Refreshing"
	}
	return "Running"
}

// targetWords is the op's target as a sentence names it: CLUSTER rewrites
// the relation, so it is named, on its index.
func targetWords(o Op) string {
	t := o.Target
	switch {
	case t.Scope == ScopeDatabase:
		return "database " + t.Object()
	case t.Scope == ScopeIndex && o.Command == Cluster:
		return pgsql.QualifiedName(t.Schema, t.Relation) + " on index " + pgsql.QuoteIdent(t.Index)
	case t.Scope == ScopeIndex:
		return "index " + t.Object()
	}
	return t.Object()
}

// Describe is the run's progress as one sentence: Doing's verb, the
// relation the command is on now (a database-wide command moves from one
// to the next), the phase and its counts, and a lock wait. p is the
// progress read, s the run's session (nil when unread); pid picks the
// run's rows. Never empty: with no row (REFRESH has no view; a command
// between phases) it is Doing's sentence, with the lock wait if any.
func Describe(o Op, p *pgmo.Progress, s *pgmo.Session, pid int) string {
	var detail string
	if p != nil {
		detail = rowDetail(o, p, pid)
	}
	msg := doingVerb(o) + " " + targetWords(o)
	if detail != "" {
		msg += ": " + detail
	} else {
		msg += "..."
	}
	if s != nil && s.WaitEventType == "Lock" {
		msg += " — waiting for a lock"
		if len(s.BlockedBy) > 0 {
			pids := slicex.Map(s.BlockedBy, strconv.Itoa)
			msg += " held by PID " + strings.Join(pids, ", ")
		}
	}
	return msg
}

// rowDetail is the phase and counts of pid's row in p, "" for none. A
// CLUSTER or VACUUM FULL reports in the cluster view, rebuilding its
// indexes in the create-index one; a VACUUM (ANALYZE) in the vacuum view,
// then the analyze one. At most one row is the run's at a time.
func rowDetail(o Op, p *pgmo.Progress, pid int) string {
	for _, r := range p.Cluster {
		if r.PID == pid {
			return withRelation(o, r.ProgressTarget, ClusterStep(r).Text)
		}
	}
	for _, r := range p.CreateIndex {
		if r.PID == pid {
			return withRelation(o, r.ProgressTarget,
				CreateIndexStep(r, !(o.Target.Scope == ScopeIndex && r.IndexName == o.Target.Index)).Text)
		}
	}
	for _, r := range p.Vacuum {
		if r.PID == pid {
			return withRelation(o, r.ProgressTarget, VacuumStep(r).Text)
		}
	}
	for _, r := range p.Analyze {
		if r.PID == pid {
			return withRelation(o, r.ProgressTarget, AnalyzeStep(r).Text)
		}
	}
	return ""
}

// withRelation puts the row's relation in front of detail when the target
// does not already name it: a database-wide command's current relation, or
// a partition a partitioned table's command has reached.
func withRelation(o Op, t pgmo.ProgressTarget, detail string) string {
	if t.RelationName == "" {
		return detail
	}
	rel := pgsql.QualifiedName(t.RelationSchema, t.RelationName)
	if o.Target.Scope != ScopeDatabase && t.RelationSchema == o.Target.Schema && t.RelationName == o.Target.Relation {
		return detail
	}
	if detail == "" {
		return rel
	}
	return rel + ", " + detail
}

// Step is one pg_stat_progress_* row worded: Text is the phase and the
// counts the view keeps for it; Done of Total is that work as numbers, for a
// percentage (Total 0: the phase counts nothing). Shared with the Activity
// Monitor's Progress tab.
type Step struct {
	Text        string
	Done, Total int64
}

// Percent is the step's work done, "21%", "" for a phase that counts none.
func (s Step) Percent() string {
	if s.Total <= 0 {
		return ""
	}
	return percent(s.Done, s.Total)
}

// counted is a phase with done of total units, worded "phase, words".
func counted(phase, words string, done, total int64) Step {
	return Step{Text: phase + ", " + words, Done: done, Total: total}
}

// VacuumStep words a pg_stat_progress_vacuum row: the heap phases count
// blocks, the index phases (17 and later) indexes.
func VacuumStep(r *pgmo.VacuumProgress) Step {
	switch r.Phase {
	case "scanning heap":
		return counted(r.Phase, ofBlocks(r.HeapBlocksScanned, r.HeapBlocksTotal), r.HeapBlocksScanned, r.HeapBlocksTotal)
	case "vacuuming heap":
		return counted(r.Phase, ofBlocks(r.HeapBlocksVacuumed, r.HeapBlocksTotal), r.HeapBlocksVacuumed, r.HeapBlocksTotal)
	case "vacuuming indexes", "cleaning up indexes":
		if r.IndexesTotal > 0 {
			return counted(r.Phase, ofUnits(r.IndexesProcessed, r.IndexesTotal, "index", "indexes"), r.IndexesProcessed, r.IndexesTotal)
		}
	}
	return Step{Text: r.Phase}
}

// AnalyzeStep words a pg_stat_progress_analyze row.
func AnalyzeStep(r *pgmo.AnalyzeProgress) Step {
	switch {
	case r.Phase == "acquiring sample rows" && r.SampleBlocksTotal > 0:
		return counted(r.Phase, ofBlocks(r.SampleBlocksScanned, r.SampleBlocksTotal), r.SampleBlocksScanned, r.SampleBlocksTotal)
	case r.Phase == "acquiring inherited sample rows" && r.ChildTablesTotal > 0:
		return counted(r.Phase, ofUnits(r.ChildTablesDone, r.ChildTablesTotal, "child table", "child tables"), r.ChildTablesDone, r.ChildTablesTotal)
	case r.Phase == "computing extended statistics" && r.ExtendedStatsTotal > 0:
		return counted(r.Phase, ofUnits(r.ExtendedStatsComputed, r.ExtendedStatsTotal, "object", "objects"), r.ExtendedStatsComputed, r.ExtendedStatsTotal)
	}
	return Step{Text: r.Phase}
}

// CreateIndexStep words a pg_stat_progress_create_index row: the index
// being built when withIndex is set (the caller's target is not already
// that index), the lockers a waiting phase waits for, then the blocks or
// tuples the phase counts.
func CreateIndexStep(r *pgmo.CreateIndexProgress, withIndex bool) Step {
	st := Step{Text: r.Phase}
	if withIndex && r.IndexName != "" {
		st.Text = pgsql.QuoteIdent(r.IndexName) + ", " + st.Text
	}
	switch {
	case r.LockersTotal > 0:
		st = counted(st.Text, ofUnits(r.LockersDone, r.LockersTotal, "transaction", "transactions"), r.LockersDone, r.LockersTotal)
		if r.CurrentLockerPID != 0 {
			st.Text += fmt.Sprintf(" (PID %d)", r.CurrentLockerPID)
		}
	case r.BlocksTotal > 0:
		st = counted(st.Text, ofBlocks(r.BlocksDone, r.BlocksTotal), r.BlocksDone, r.BlocksTotal)
	case r.TuplesTotal > 0:
		st = counted(st.Text, fmt.Sprintf("%s of %s rows (%s)", thousands(r.TuplesDone), thousands(r.TuplesTotal),
			percent(r.TuplesDone, r.TuplesTotal)), r.TuplesDone, r.TuplesTotal)
	}
	return st
}

// ClusterStep words a pg_stat_progress_cluster row (CLUSTER, VACUUM FULL):
// a sequential scan counts blocks, writing counts rows, the index rebuild
// counts indexes.
func ClusterStep(r *pgmo.ClusterProgress) Step {
	switch r.Phase {
	case "seq scanning heap":
		if r.HeapBlocksTotal > 0 {
			return counted(r.Phase, ofBlocks(r.HeapBlocksScanned, r.HeapBlocksTotal), r.HeapBlocksScanned, r.HeapBlocksTotal)
		}
	case "index scanning heap", "sorting tuples":
		return Step{Text: r.Phase + ", " + plural(r.HeapTuplesScanned, "row", "rows") + " read"}
	case "writing new heap":
		return Step{Text: r.Phase + ", " + plural(r.HeapTuplesWritten, "row", "rows") + " written"}
	case "rebuilding index":
		return Step{Text: r.Phase + ", " + plural(r.IndexRebuildCount, "index", "indexes") + " done"}
	}
	return Step{Text: r.Phase}
}

// CopyStep words a pg_stat_progress_copy row, which has no phase: the
// bytes against the source file's size where there is one, and the rows.
func CopyStep(r *pgmo.CopyProgress) Step {
	rows := plural(r.TuplesProcessed, "row", "rows")
	if r.TuplesExcluded > 0 {
		rows += ", " + thousands(r.TuplesExcluded) + " excluded"
	}
	if r.TuplesSkipped > 0 {
		rows += ", " + thousands(r.TuplesSkipped) + " skipped"
	}
	if r.BytesTotal > 0 {
		return Step{Text: fmt.Sprintf("%s of %s (%s), %s", Size(r.BytesProcessed), Size(r.BytesTotal),
			percent(r.BytesProcessed, r.BytesTotal), rows), Done: r.BytesProcessed, Total: r.BytesTotal}
	}
	return Step{Text: Size(r.BytesProcessed) + ", " + rows}
}

// BaseBackupStep words a pg_stat_progress_basebackup row: the bytes
// streamed against the estimate where one was made, and the tablespaces.
func BaseBackupStep(r *pgmo.BaseBackupProgress) Step {
	st := Step{Text: r.Phase}
	if r.Phase != "streaming database files" {
		return st
	}
	if r.BackupTotal > 0 {
		st = counted(r.Phase, fmt.Sprintf("%s of %s (%s)", Size(r.BackupStreamed), Size(r.BackupTotal),
			percent(r.BackupStreamed, r.BackupTotal)), r.BackupStreamed, r.BackupTotal)
	} else {
		st.Text += ", " + Size(r.BackupStreamed)
	}
	if r.TablespacesTotal > 1 {
		st.Text += ", " + ofUnits(r.TablespacesStreamed, r.TablespacesTotal, "tablespace", "tablespaces")
	}
	return st
}

// ofUnits is "3 of 7 indexes".
func ofUnits(done, total int64, one, many string) string {
	return thousands(done) + " of " + plural(total, one, many)
}

// Size is n bytes as pg_size_pretty words it, a tenth kept below 10: "512
// bytes", "8.0 kB", "123 MB".
func Size(n int64) string {
	units := []string{"kB", "MB", "GB", "TB", "PB"}
	if n < 1024 && n > -1024 {
		return plural(n, "byte", "bytes")
	}
	v := float64(n) / 1024
	u := 0
	for (v >= 1024 || v <= -1024) && u < len(units)-1 {
		v /= 1024
		u++
	}
	if v < 10 && v > -10 {
		return fmt.Sprintf("%.1f %s", v, units[u])
	}
	return fmt.Sprintf("%.0f %s", v, units[u])
}

// ofBlocks is "1,234 of 5,678 blocks (21%)".
func ofBlocks(done, total int64) string {
	return fmt.Sprintf("%s of %s (%s)", thousands(done), plural(total, "block", "blocks"), percent(done, total))
}

// percent is done of total, whole, capped at 100 (a relation grows while
// it is scanned).
func percent(done, total int64) string {
	if total <= 0 {
		return "0%"
	}
	return strconv.FormatInt(min(100, done*100/total), 10) + "%"
}

// plural is n and the noun for it.
func plural(n int64, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return thousands(n) + " " + many
}

// thousands is n with comma-grouped digits.
func thousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}
