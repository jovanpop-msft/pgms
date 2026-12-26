package query

// plan.go is a query window's EXPLAIN: the Estimated Execution Plan
// (ExplainEstimated) and Include Actual Execution Plan (WithActualPlan) of
// gossms's query session, which SQL Server served with SET SHOWPLAN_XML and
// SET STATISTICS XML. PostgreSQL has EXPLAIN alone, and EXPLAIN ANALYZE
// returns the plan instead of the rows, so an actual plan is the run of the
// statement under EXPLAIN ANALYZE (docs/decisions.md § Query window plans).
//
// EXPLAIN goes to the session itself, never a pool: the statement may read
// the session's temporary tables, follow its search_path or sit in its open
// transaction. Each one runs in a transaction that is then rolled back — a
// block of its own on an idle session, a savepoint inside an open block —
// as pgmo's Database.Explain does: ANALYZE executes the statement, and the
// rollback is what makes the actual plan of an UPDATE safe to ask for. The
// savepoint also keeps a failed EXPLAIN from failing the user's block.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/sqltext"
)

// planMode is which plan a run captures.
type planMode int

const (
	planNone      planMode = iota // Execute: no plan
	planEstimated                 // ExplainEstimated: EXPLAIN, nothing runs
	planActual                    // WithActualPlan: EXPLAIN ANALYZE, rolled back
)

// WithActualPlan runs each statement EXPLAIN takes (Explainable) under
// EXPLAIN (ANALYZE, BUFFERS; IO from 19) in a transaction then rolled back, collecting
// its plan in Result.PlanJSON instead of its rows: what it changes is
// undone. The script's other statements run as Execute runs them, and keep
// their effects. A RowSink run (Results To File) ignores it.
func WithActualPlan() Option {
	return func(o *runOptions) { o.plan = planActual }
}

// ExplainEstimated plans each statement of script EXPLAIN takes, executing
// none of them, and returns the plans in Result.PlanJSON. A statement
// EXPLAIN cannot take is not run either; Messages says it was skipped. The
// first error stops the script, as Execute's does. Its notes and errors
// name the editor's lines as Execute's (WithOrigin).
func (s *Session) ExplainEstimated(ctx context.Context, script string, opts ...Option) *Result {
	return s.execute(ctx, script, nil, append(opts, func(o *runOptions) { o.plan = planEstimated }))
}

// explainSavepoint is the savepoint an EXPLAIN inside an open transaction
// block runs under.
const explainSavepoint = "pgms_explain"

// explainEndTimeout bounds the ROLLBACK after an EXPLAIN, sent even when
// the run was cancelled.
const explainEndTimeout = 30 * time.Second

// explainOptions are the EXPLAIN options for mode: TIMING and SUMMARY as
// EXPLAIN ANALYZE has them by default, and BUFFERS, which 18 adds to
// ANALYZE and every release can report (pgmo sends every option
// explicitly); and on a server of version 19 or later IO, the prefetching and
// I/O requests of its scans.
func explainOptions(mode planMode, version pgmo.ServerVersion) pgmo.ExplainOptions {
	if mode == planActual {
		return pgmo.ExplainOptions{Analyze: true, Buffers: true, Timing: true, Summary: true,
			IO: version >= pgmo.PostgreSQL19}
	}
	return pgmo.ExplainOptions{}
}

// planDoc is one explained statement: EXPLAIN's document and the text.
type planDoc struct {
	json []byte
	text string
}

// explainStatement runs st, the script's statement n, under EXPLAIN in a
// transaction it rolls back, recording its plans on r. Its outcome is
// runStatement's: an error stops the script.
func (s *Session) explainStatement(r *run, n int, st sqltext.Statement) stmtOutcome {
	res := r.res
	eo := explainOptions(r.opts.plan, s.version)
	eo.Verbose = r.opts.verbose
	head, err := eo.Prefix(s.version)
	if err != nil {
		res.addError(err.Error())
		return stmtFailed
	}
	pc := s.conn.PgConn()
	var begin, end []string
	switch TxStatus(pc.TxStatus()) {
	case TxIdle:
		begin, end = []string{"BEGIN"}, []string{"ROLLBACK"}
	case TxActive:
		begin = []string{"SAVEPOINT " + explainSavepoint}
		end = []string{"ROLLBACK TO SAVEPOINT " + explainSavepoint, "RELEASE SAVEPOINT " + explainSavepoint}
	}
	if len(begin) > 0 && r.opts.customPlans && sqltext.FirstKeyword(st.Text) == "EXECUTE" {
		begin = append(begin, "SET LOCAL plan_cache_mode = force_custom_plan")
	}
	// A failed block (TxFailed) gets neither: the server refuses the
	// EXPLAIN as it refuses everything there, and says why.
	for _, stmt := range begin {
		if _, err := pc.Exec(r.ctx, stmt).ReadAll(); err != nil {
			res.Messages = append(res.Messages, statementError(r.ctx, s.mapError(err), st, r.opts.origin)...)
			return stmtFailed
		}
	}
	values, oids := paramArgs(r.opts.params)
	rr := pc.ExecParams(r.ctx, head+st.Text, values, oids, nil, nil)
	var doc []byte
	for rr.NextRow() {
		if vals := rr.Values(); len(vals) > 0 {
			doc = append(doc, vals[0]...)
		}
	}
	_, err = rr.Close()
	if len(end) > 0 {
		// Sent even after a cancel: the block must not outlive the EXPLAIN.
		ectx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), explainEndTimeout)
		for _, stmt := range end {
			if _, endErr := pc.Exec(ectx, stmt).ReadAll(); endErr != nil {
				if err == nil {
					err = endErr
				}
				break
			}
		}
		cancel()
	}
	if err != nil {
		res.Messages = append(res.Messages, statementError(r.ctx, s.mapError(shiftPosition(err, head)), st, r.opts.origin)...)
		return stmtFailed
	}
	count := len(planEntries(doc))
	res.addNote(planNote(r.opts.plan, n, st.Text, r.planCount+1, count))
	r.plans = append(r.plans, planDoc{json: doc, text: strings.TrimSpace(st.Text)})
	r.planCount += count
	return stmtDone
}

// planNote is the Messages note for statement n, text, whose EXPLAIN gave
// count plans, numbered from first as mergePlans' document holds them.
// Rules make it other than one: DO ALSO adds plans, and DO INSTEAD NOTHING
// leaves none.
func planNote(mode planMode, n int, text string, first, count int) string {
	kw := sqltext.FirstKeyword(text)
	if kw == "(" {
		kw = "SELECT"
	}
	if count == 0 {
		return fmt.Sprintf("Statement %d (%s) has no plan: a rule rewrites it to nothing (DO INSTEAD NOTHING).", n, kw)
	}
	plans := fmt.Sprintf("Plan %d", first)
	if count > 1 {
		plans = fmt.Sprintf("Plans %d to %d", first, first+count-1)
	}
	did := "planned, not executed"
	if mode == planActual {
		did = "executed under EXPLAIN ANALYZE and rolled back"
	}
	if count > 1 {
		return fmt.Sprintf("%s: %s, which rules rewrite to %d statements, %s.", plans, kw, count, did)
	}
	return fmt.Sprintf("%s: %s %s.", plans, kw, did)
}

// shiftPosition moves the position of the server's error err from the
// EXPLAIN it ran to the statement after head, so the caret and the
// editor's line are the statement's. An error placed in head itself has
// none.
func shiftPosition(err error, head string) error {
	pe, ok := errors.AsType[*pgconn.PgError](err)
	if !ok || pe.Position <= 0 {
		return err
	}
	shifted := *pe
	shifted.Position = max(pe.Position-int32(utf8.RuneCountInString(head)), 0)
	return &shifted
}

// skipNote is the Messages note for statement n of an estimated plan,
// which EXPLAIN cannot take.
func skipNote(n int, text string) string {
	kw := sqltext.FirstKeyword(text)
	if kw == "" || kw == "(" {
		kw = "it"
	}
	return fmt.Sprintf("Statement %d (%s) was not planned: EXPLAIN takes SELECT, INSERT, UPDATE, DELETE, MERGE, VALUES, "+
		"EXECUTE, DECLARE and CREATE TABLE or MATERIALIZED VIEW … AS. It did not run.", n, kw)
}

// mergePlans joins the run's EXPLAIN documents into one, each entry led by
// its "Query Text" as auto_explain writes it: a document File > Save can
// write and the plan viewer reads back. Laid out as EXPLAIN lays out its
// own. nil when they hold no entry.
func mergePlans(plans []planDoc) []byte {
	var b bytes.Buffer
	b.WriteString("[")
	n := 0
	for _, p := range plans {
		for _, e := range planEntries(p.json) {
			if n > 0 {
				b.WriteString(",")
			}
			n++
			if e[0] == '"' { // a utility statement's: it takes no "Query Text"
				b.WriteString("\n  ")
				b.Write(e)
				continue
			}
			b.WriteString("\n  {\n    \"Query Text\": ")
			b.Write(jsonString(p.text))
			if rest := bytes.TrimSpace(e[1:]); len(rest) > 0 && rest[0] != '}' {
				b.WriteString(",")
			}
			b.Write(e[1:])
		}
	}
	if n == 0 {
		return nil
	}
	b.WriteString("\n]")
	return b.Bytes()
}

// planEntries are the entries of doc, one statement's EXPLAIN document: an
// object for a plan, a string for a utility statement a rule adds
// ("Notify"). None for a statement a rule rewrites to nothing, nor for what
// is not EXPLAIN's, which the viewer would refuse anyway. An analyzed MERGE's
// document, which the server may write as invalid JSON, is repaired.
func planEntries(doc []byte) []json.RawMessage {
	var all, entries []json.RawMessage
	if err := json.Unmarshal(pgmo.RepairExplainJSON(doc), &all); err != nil {
		return nil
	}
	for _, e := range all {
		if e = bytes.TrimSpace(e); len(e) >= 2 && (e[0] == '"' || e[0] == '{') {
			entries = append(entries, e)
		}
	}
	return entries
}

// jsonString is s as a JSON string, HTML characters left as they are.
func jsonString(s string) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a string always encodes
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

// explainable are the first keywords of the statements EXPLAIN takes; WITH
// and TABLE start a SELECT. CREATE is Explainable's own to tell. REFRESH
// MATERIALIZED VIEW is left out though the grammar takes it: EXPLAIN answers
// "Utility Statement", no plan.
var explainable = map[string]bool{
	"SELECT": true, "INSERT": true, "UPDATE": true, "DELETE": true, "MERGE": true, "VALUES": true,
	"WITH": true, "TABLE": true, "EXECUTE": true, "DECLARE": true,
}

// Explainable reports whether EXPLAIN takes text, a statement: by its first
// keyword, as the server's grammar tells them apart, a CREATE by being
// CREATE TABLE … AS or CREATE MATERIALIZED VIEW … AS.
func Explainable(text string) bool {
	kw := sqltext.FirstKeyword(text)
	if kw == "CREATE" {
		return sqltext.IsCreateTableAs(text)
	}
	return kw == "(" || explainable[kw]
}

// writeKeywords are the statements whose purpose is to change data: under
// Include Actual Execution Plan they run and are rolled back.
var writeKeywords = []string{"INSERT", "UPDATE", "DELETE", "MERGE"}

// Writes reports whether text, a statement EXPLAIN takes, changes data: an
// INSERT, UPDATE, DELETE or MERGE (a WITH that holds one), a CREATE TABLE
// or MATERIALIZED VIEW … AS, a SELECT … INTO, or an EXECUTE, whose
// prepared statement may be any of them. A function a SELECT calls may
// write too, which the text does not tell.
func Writes(text string) bool {
	switch kw := sqltext.FirstKeyword(text); kw {
	case "INSERT", "UPDATE", "DELETE", "MERGE", "CREATE", "EXECUTE":
		return true
	case "WITH":
		for _, w := range writeKeywords {
			if sqltext.HasWord(text, w) {
				return true
			}
		}
		return sqltext.HasWord(text, "INTO")
	case "SELECT", "(":
		return sqltext.HasWord(text, "INTO")
	}
	return false
}
