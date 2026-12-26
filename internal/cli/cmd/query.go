package cmd

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgms/internal/cli/connect"
	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/safety"
	"github.com/radix29/pgms/internal/cli/spec"
	"github.com/radix29/pgms/internal/config"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/pgms/internal/query"
)

// The SQL input options every query command takes, exactly one of them.
const (
	optSQL       = "sql"
	optFile      = "file"
	optSQLBase64 = "sql-base64"
)

// The options of the commands that run SQL.
const (
	optAllow       = "allow"
	optProfile     = "profile"
	optDryRun      = "dry-run"
	optTimeout     = "timeout"
	optTransaction = "transaction"

	optMaxRowsAffected = "max-rows-affected"
)

// defaultTimeout is --timeout's default, in seconds.
const defaultTimeout = 60

// --transaction's values.
const (
	tranAuto     = "auto"
	tranCommit   = "commit"
	tranRollback = "rollback"
)

// What a wrapped run's transaction came to: the "transaction" field.
const (
	outcomeCommitted     = "committed"
	outcomeRolledBack    = "rolled-back"
	outcomeEndedByScript = "ended-by-script"
	outcomeUnknown       = "unknown"
)

// QueryCommands is the query group: its node and its commands.
func QueryCommands(d Deps) []*spec.Command {
	return []*spec.Command{
		{
			Path:    []string{"query"},
			Summary: "Run, parse and classify SQL",
			Description: "The query editor's commands. Every one takes its SQL from exactly one of --sql (-Q), " +
				"--file (-i; - reads stdin) or --sql-base64. For anything but a one-line query prefer --file - or " +
				"--sql-base64: no shell can damage them.",
			Class: spec.ClassRead,
		},
		{
			Path:    []string{"query", "classify"},
			Summary: "Report each statement's operation class (read, write, ddl, admin) and the script's",
			Description: "Classifies without connecting: one row per statement with its line, class, leading " +
				"keywords, the object it acts on, why it is above its leader's class, and flags " +
				"(transaction-control, not-in-transaction, dynamic-sql, exec, sequence-advance, uncounted). " +
				"Anything unrecognised counts as write, and so does a call of a function that is not a built-in " +
				"read function. With --allow it also applies the check a run would and answers BLOCKED, exit 7, " +
				"when the script would be refused.",
			Options: append(sqlInputOptions(),
				spec.Option{Name: optAllow, Type: spec.TypeEnum, Enum: classNames(),
					Help: "Check the script against this class, as a run with --allow would"}),
			Class: spec.ClassRead,
			Run:   d.queryClassify,
			Examples: []string{
				"pgms query classify --file fix.sql",
				"pgms query classify --file - --allow write -o json",
				"pgms query classify --sql-base64 VVBEQVRFIHQgU0VUIHggPSAx",
			},
		},
		{
			Path:    []string{"query", "run"},
			Summary: "Run SQL and return its result sets, messages and rows affected",
			Description: "Runs the script on one session, as a query window does: temporary tables and SET carry " +
				"across its statements, and nothing carries across calls. The script is classified first and refused " +
				"(BLOCKED, exit 7, before connecting) when it is above --allow (default read) or the profile's ceiling. " +
				"The run stops at the first statement that fails. --transaction rollback runs the whole script in one " +
				"transaction block and rolls it back, to measure rowsAffected without keeping the change (DDL " +
				"included: PostgreSQL's is transactional); commit commits it only when every statement succeeded; " +
				"--max-rows-affected n commits only when at most n rows changed too, else rolls back (BLOCKED, exit 7), " +
				"and refuses a script whose changes the server's row counts do not all show: code the classifier " +
				"cannot see, TRUNCATE, or a written table with a trigger, a rule or a cascading foreign key. " +
				"--dry-run classifies and checks without connecting. --param n=value:type binds $n of a one-statement " +
				"script as a parameter of that type, so a value is never pasted into the SQL; the script is classified " +
				"as written.",
			Options: append(append(append(sqlInputOptions(), ConnectOptions()...), runOptions()...),
				maxRowsAffectedOption(), timeoutOption(), paramOption()),
			Class: spec.ClassRead,
			Run:   d.queryRun,
			Examples: []string{
				"pgms query run -p dev --file report.sql",
				"pgms query run -p dev --file - -o json",
				"pgms query run -p dev --file fix.sql --allow write --transaction rollback",
				"pgms query run -p dev --file migrate.sql --allow ddl --transaction commit",
				"pgms query run -p dev --file fix.sql --allow write --max-rows-affected 10",
				"pgms query run -p dev --file fix.sql --allow write --dry-run",
				"pgms query run -p dev --file big.sql --out-file rows.csv",
				"pgms query run -p dev --file by-id.sql --param 1=42:int4 --param 2=2026-01-01:date",
			},
		},
		{
			Path:    []string{"query", "parse"},
			Summary: "Check SQL on the server without running it (the protocol's Parse message)",
			Description: "Sends each statement to the server as the extended protocol's Parse message and never " +
				"executes it, so no --allow is needed whatever the script does. Every statement is checked, so every " +
				"error comes back in one call: SQL_ERROR (exit 5) with its script line. A SELECT, INSERT, UPDATE, " +
				"DELETE, MERGE or VALUES, and the query inside EXPLAIN, CREATE TABLE ... AS, DECLARE and CALL, also has " +
				"its names and types resolved, as PREPARE does: a table the script creates earlier does not exist yet, " +
				"since nothing ran. Other statements (CREATE, ALTER, SET, ...) are checked for syntax only. A psql " +
				"meta-command or COPY ... STDIN, which query run refuses, is reported as an error.",
			Options: append(append(sqlInputOptions(), ConnectOptions()...), timeoutOption()),
			Class:   spec.ClassRead,
			Run:     d.queryParse,
			Examples: []string{
				"pgms query parse -p dev --file fix.sql",
				"pgms query parse -p dev --file - -o json",
			},
		},
	}
}

// runOptions is the options that gate and wrap a run: --allow, --dry-run and
// --transaction.
func runOptions() []spec.Option {
	return []spec.Option{
		{Name: optAllow, Type: spec.TypeEnum, Enum: classNames(), Default: string(spec.ClassRead),
			Help: "Highest operation class the script may reach; the profile's ceiling (max_allow) caps it"},
		{Name: optDryRun, Type: spec.TypeBool,
			Help: "Classify and check the script as a run would, without connecting or running anything"},
		{Name: optTransaction, Type: spec.TypeEnum, Enum: []string{tranAuto, tranCommit, tranRollback},
			Default: tranAuto,
			Help:    "auto: each statement commits itself; rollback: run in one transaction block and roll it back; commit: commit it only if every statement succeeded"},
	}
}

// maxRowsAffectedOption is query run's alone: plan actual rolls every
// statement it explains back.
func maxRowsAffectedOption() spec.Option {
	return spec.Option{Name: optMaxRowsAffected, Type: spec.TypeInt,
		Help: "Run in one transaction block and commit only if at most this many rows changed; over it, roll back and answer BLOCKED"}
}

// maxTimeout bounds --timeout: int32 seconds (about 68 years), well inside
// time.Duration. Unbounded, a large value wrapped on the multiply into a
// negative or sub-second timeout, cutting a run short at once.
const maxTimeout = math.MaxInt32

func timeoutOption() spec.Option {
	return spec.Option{Name: optTimeout, Type: spec.TypeInt, Default: strconv.Itoa(defaultTimeout),
		Help: fmt.Sprintf("Seconds the script may run, 0 to %d (the connect has --connect-timeout); 0 is no limit", maxTimeout)}
}

func classNames() []string {
	return []string{string(spec.ClassRead), string(spec.ClassWrite), string(spec.ClassDDL), string(spec.ClassAdmin)}
}

func usageError(msg, hint string) *output.Error {
	return output.NewError(output.CodeUsageError, msg, hint)
}

func (d Deps) queryClassify(_ context.Context, inv *spec.Invocation) (*output.Result, error) {
	script, err := readSQL(inv)
	if err != nil {
		return nil, err
	}
	sc := safety.Classify(script)
	if !inv.Given[optAllow] {
		return classification(sc, "", nil), nil
	}
	allow := spec.Class(inv.Values[optAllow].(string))
	blocked := safety.Check(sc, safety.Policy{Allow: allow})
	res := classification(sc, allow, blocked)
	if blocked != nil {
		return res, blockedError(blocked)
	}
	return res, nil
}

// classification is query classify's answer, which query run --dry-run gives
// too: the summary record, with allowedClass when a check ran and statements
// when it refused, and one row per statement.
func classification(sc *safety.Script, allowed spec.Class, blocked *safety.Blocked) *output.Result {
	res := &output.Result{Fields: []output.Field{{Key: "detectedClass", Value: string(sc.Class)}}}
	if allowed != "" {
		res.Fields = append(res.Fields, output.Field{Key: "allowedClass", Value: string(allowed)})
	}
	res.Fields = append(res.Fields,
		output.Field{Key: "flags", Value: strings.Join(sc.Flags.Names(), ", ")},
		output.Field{Key: "statementCount", Value: strconv.Itoa(len(sc.Statements))})
	res.Sets = []output.Set{statementSet(sc.Statements)}
	if blocked != nil {
		res.Fields = append(res.Fields, output.Field{Key: "statements", Value: blocked.Describe()})
	}
	return res
}

// blockedResult is a refused run's answer: the record fields that name what
// was refused (DETECTED_CLASS, ALLOWED_CLASS, STATEMENTS) and the BLOCKED
// error.
func blockedResult(b *safety.Blocked) (*output.Result, error) {
	return &output.Result{Fields: []output.Field{
		{Key: "detectedClass", Value: string(b.Detected)},
		{Key: "allowedClass", Value: string(b.Allowed)},
		{Key: "statements", Value: b.Describe()},
	}}, blockedError(b)
}

// statementSet is the classification as a result set, one row per statement.
func statementSet(stmts []safety.Statement) output.Set {
	set := output.Set{Columns: []output.Column{
		{Name: "line", Type: "int4"}, {Name: "class"}, {Name: "leader"},
		{Name: "object", Nullable: true}, {Name: "reason", Nullable: true}, {Name: "flags"},
	}}
	for _, st := range stmts {
		set.Rows = append(set.Rows, []*string{
			ptr(strconv.Itoa(st.Line)), ptr(string(st.Class)), ptr(st.Leader),
			orNull(st.Object), orNull(st.Reason), ptr(strings.Join(st.Flags.Names(), ", ")),
		})
	}
	set.TotalRowCount = len(set.Rows)
	return set
}

// blockedError is a refusal as the error Main reports: BLOCKED, exit 7.
func blockedError(b *safety.Blocked) *output.Error {
	return output.NewError(output.CodeBlocked, b.Message, b.Hint)
}

// Session is the query session a query command runs on: *query.Session, or a
// test's stand-in.
type Session interface {
	Execute(ctx context.Context, script string, opts ...query.Option) *query.Result
	ExecuteToSink(ctx context.Context, script string, sink query.RowSink, opts ...query.Option) *query.Result
	ExplainEstimated(ctx context.Context, script string, opts ...query.Option) *query.Result
	ExplainWhatIf(ctx context.Context, script string, w query.WhatIf, opts ...query.Option) *query.WhatIfResult
	SuggestIndexes(ctx context.Context, script string, opts ...query.Option) *query.WhatIfResult
	Parse(ctx context.Context, script string, opts ...query.Option) *query.Result
	Database() string
	EndTransaction(ctx context.Context, commit bool) error
	ParamTypes(ctx context.Context, names []string) ([]query.ParamType, error)
	Close()
}

// OpenQuerySession is Deps.OpenSession: a query.Session on sc's server, in
// database when it is not empty.
func OpenQuerySession(ctx context.Context, sc *db.ServerConn, database string) (Session, error) {
	ctx, settle := sc.SSHSessionStart(ctx)
	s, _, err := query.Open(ctx, sc.Server, database)
	if err = settle(err); err != nil {
		return nil, err
	}
	return s, nil
}

// runSettings is query run's execution options, checked.
type runSettings struct {
	allow       spec.Class
	dryRun      bool
	transaction string        // tranAuto, tranCommit, tranRollback
	timeout     time.Duration // 0: none

	limited         bool  // --max-rows-affected given
	maxRowsAffected int64 // its value
}

// wrapped reports whether the script runs inside one transaction block the
// command ends itself.
func (r runSettings) wrapped() bool { return r.limited || r.transaction != tranAuto }

func readRunSettings(inv *spec.Invocation) (runSettings, error) {
	r := runSettings{
		allow:       spec.Class(inv.Values[optAllow].(string)),
		dryRun:      inv.Values[optDryRun].(bool),
		transaction: inv.Values[optTransaction].(string),
	}
	if inv.Given[optMaxRowsAffected] {
		n := inv.Values[optMaxRowsAffected].(int)
		if n < 0 {
			return r, usageError(fmt.Sprintf("--max-rows-affected: %d is negative", n), "0 commits only a script that changes no row.")
		}
		r.limited, r.maxRowsAffected = true, int64(n)
	}
	var err error
	r.timeout, err = readTimeout(inv)
	return r, err
}

func readTimeout(inv *spec.Invocation) (time.Duration, error) {
	secs := inv.Values[optTimeout].(int)
	if secs < 0 || secs > maxTimeout {
		return 0, usageError(fmt.Sprintf("--timeout: %d is not a number of seconds from 0 to %d", secs, maxTimeout), "0 means no limit.")
	}
	return time.Duration(secs) * time.Second, nil
}

// profileCeiling is the configuration and the profile's ceiling for the
// --profile given; an ad-hoc call reads no configuration and has no ceiling.
func (d Deps) profileCeiling(inv *spec.Invocation) (*config.Config, string, spec.Class, error) {
	name := inv.Values[optProfile].(string)
	if name == "" {
		return &config.Config{}, "", "", nil
	}
	cfg, c, err := d.profileConfig(name)
	if err != nil {
		return nil, "", "", err
	}
	if c.SSH != nil {
		// Steps 1 and 2, before a client tool is looked for.
		if err := connect.Refusal(inv.Command, c); err != nil {
			return nil, "", "", err
		}
	}
	return cfg, name, spec.Class(c.Ceiling()), nil
}

// connected is a command's open connection and query session.
type connected struct {
	target *connect.Target
	conn   *db.ServerConn
	sess   Session
}

func (c *connected) close() {
	if c.sess != nil {
		c.sess.Close()
	}
	c.conn.Close()
}

// connectSession connects as inv asks and opens the query session; res's
// header names the target from the start, so a failure says where it failed.
// readOnly is dial's.
func (d Deps) connectSession(ctx context.Context, inv *spec.Invocation, cfg *config.Config, profile string, readOnly bool, res *output.Result) (*connected, error) {
	t, sc, err := d.dial(ctx, inv, cfg, profile, readOnly, res)
	if err != nil {
		return nil, err
	}
	c := &connected{target: t, conn: sc}
	if c.sess, err = d.OpenSession(ctx, sc, t.Conn.Database); err != nil {
		c.close()
		return nil, connect.Classify(err, false, t)
	}
	return c, nil
}

// withTimeout bounds ctx by d; 0 is no bound.
func withTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d == 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, d)
}

func timeoutError(d time.Duration) *output.Error {
	return output.NewError(output.CodeTimeout, fmt.Sprintf("the script ran longer than --timeout %d s and was cancelled", int(d/time.Second)),
		"Raise --timeout (0 is no limit), or narrow the query.")
}

// scriptInput is a run's script, read once: the text, its --param
// values (checked offline; bound once connected) and its classification.
type scriptInput struct {
	script string
	params []param // nil without --param
	sc     *safety.Script
}

// readScriptInput reads the SQL input option and --param, where the
// command has it, and classifies the script as written.
func readScriptInput(inv *spec.Invocation) (scriptInput, error) {
	script, err := readSQL(inv)
	if err != nil {
		return scriptInput{}, err
	}
	in := scriptInput{script: script}
	values, _ := inv.Values[optParam].([]string)
	if in.params, err = readParams(values, script); err != nil {
		return in, err
	}
	in.sc = safety.Classify(script)
	return in, nil
}

func (d Deps) queryRun(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	in, err := readScriptInput(inv)
	if err != nil {
		return nil, err
	}
	run, err := readRunSettings(inv)
	if err != nil {
		return nil, err
	}
	res, _, err := d.runScript(ctx, inv, in, run,
		func(ctx context.Context, sess Session, script string, opts []query.Option) *query.Result {
			return sess.ExecuteToSink(ctx, script, &rowSink{Sink: inv.Sink}, opts...)
		})
	return res, err
}

// runExec sends a run's script on sess with opts: query run streams the rows
// to the command's sink, plan actual captures the plans.
type runExec func(ctx context.Context, sess Session, script string, opts []query.Option) *query.Result

// runScript is the run query run and plan actual share: the check against
// --allow and the profile's ceiling before anything connects (answering
// --dry-run), the session's setup (--param's types, the wrapping
// transaction), the script through exec, then the timeout, stop-on-error
// and the transaction's end. qr is exec's result, nil when the script was
// not sent.
func (d Deps) runScript(ctx context.Context, inv *spec.Invocation, in scriptInput, run runSettings, exec runExec) (res *output.Result, qr *query.Result, err error) {
	sc := in.sc
	inv.Audit.Class = sc.Class
	cfg, profile, ceiling, err := d.profileCeiling(inv)
	if err != nil {
		return nil, nil, err
	}
	noteTarget(inv, cfg, profile)
	// The check runs before anything connects: a refused script never reaches
	// the server, and --dry-run answers the same refusal.
	policy := safety.Policy{Allow: run.allow, Ceiling: ceiling, Transaction: run.wrapped(), MaxRowsAffected: run.limited}
	blocked := safety.Check(sc, policy)
	if blocked == nil && sc.Class != spec.ClassRead {
		if err := checkAudit(inv); err != nil {
			return nil, nil, err
		}
	}
	if run.dryRun {
		res := classification(sc, policy.Allowed(), blocked)
		if blocked != nil {
			return res, nil, blockedError(blocked)
		}
		return res, nil, nil
	}
	if blocked != nil {
		res, err := blockedResult(blocked)
		return res, nil, err
	}

	res = &output.Result{}
	// Held at read, the server refuses the writes the classifier missed.
	readOnly := policy.Allowed() == spec.ClassRead
	c, err := d.connectSession(ctx, inv, cfg, profile, readOnly, res)
	if err != nil {
		return res, nil, err
	}
	defer c.close()
	if run.wrapped() && sc.Flags.Has(safety.FlagSequence) {
		defer func() { warnSequenceRollback(res, sc) }()
	}

	rctx, cancel := withTimeout(ctx, run.timeout)
	defer cancel()
	timedOut := func() bool { return ctx.Err() == nil && errors.Is(rctx.Err(), context.DeadlineExceeded) }

	var opts []query.Option
	if in.params != nil {
		// The types resolve on the session, under the search_path the
		// script sees; nothing of the script has been sent yet.
		bound, err := bindParams(rctx, c.sess, in.params)
		if err != nil {
			if timedOut() {
				return res, nil, timeoutError(run.timeout)
			}
			return res, nil, err
		}
		opts = append(opts, query.WithParams(bound))
	}

	if run.limited {
		// The offline check passed; what each write's target does beyond its
		// own rows needs the server.
		blocked, err := checkWriteTargets(rctx, c.conn.Server, sc, policy)
		switch {
		case timedOut():
			return res, nil, timeoutError(run.timeout)
		case err != nil:
			return res, nil, readError(err)
		case blocked != nil:
			b, err := blockedResult(blocked)
			res.Fields = b.Fields
			return res, nil, err
		}
	}

	if run.wrapped() {
		if pre := c.sess.Execute(rctx, "BEGIN"); pre.HasErrors() {
			collect(res, pre, rctx.Err() != nil)
			if timedOut() {
				res.Errors = append([]*output.Error{timeoutError(run.timeout)}, res.Errors...)
			}
			return res, nil, nil
		}
	}

	qr = exec(rctx, c.sess, in.script, opts)
	collect(res, qr, rctx.Err() != nil)
	if readOnly {
		hintReadOnly(res, "The script was classed read, so it ran on a read-only session, and something in it tried to write: "+
			"a function the classifier does not see, behind an operator, a cast or a view. "+
			"If the change is intended, run it with pgms query run --allow write (the profile's ceiling must allow it).")
	}

	switch {
	case ctx.Err() != nil:
		// Main reports CANCELLED; closing the session (deferred) makes the
		// server roll back an open transaction.
		if run.wrapped() {
			res.Fields = append(res.Fields, output.Field{Key: "transaction", Value: outcomeRolledBack})
		}
		return res, qr, nil
	case timedOut():
		res.Errors = append([]*output.Error{timeoutError(run.timeout)}, res.Errors...)
		if run.wrapped() {
			res.Fields = append(res.Fields, output.Field{Key: "transaction", Value: outcomeRolledBack})
		}
		return res, qr, nil
	}
	if !qr.SessionLost && qr.Stopped {
		res.Warnings = append(res.Warnings, fmt.Sprintf(
			"The run stopped at the failing statement: %d of %d statements were sent, later ones did not run.",
			qr.Statements, len(sc.Statements)))
	}
	if run.wrapped() {
		endTransaction(ctx, c.sess, qr, run, res)
	}
	return res, qr, nil
}

// warnSequenceRollback warns, after a wrapped run that rolled back, that the
// script's nextval or setval left its sequences advanced: a sequence takes
// its values outside the transaction, so the rollback does not return them.
// It is reported, not refused (docs/cli.md § Transactions).
func warnSequenceRollback(res *output.Result, sc *safety.Script) {
	var lines []string
	for _, st := range sc.Statements {
		if st.Flags.Has(safety.FlagSequence) {
			lines = append(lines, strconv.Itoa(st.Line))
		}
	}
	for _, f := range res.Fields {
		if f.Key == "transaction" && f.Value == outcomeRolledBack {
			res.Warnings = append(res.Warnings, "nextval/setval (line "+strings.Join(lines, ", ")+
				") advanced its sequence, and the rollback does not undo that: the values it took are gone.")
			return
		}
	}
}

// endTransaction ends a wrapped run's transaction block by its outcome and
// records that outcome in res: rolled back unless the run asked to commit,
// every statement succeeded and the rows changed stayed within
// --max-rows-affected.
//
// The script cannot end the block itself (safety.Check refuses it), and a
// procedure called inside a block cannot COMMIT (PostgreSQL refuses it), so
// a block found closed after the run (TxIdle) is reported as an error: the
// changes may have been committed.
func endTransaction(ctx context.Context, sess Session, qr *query.Result, run runSettings, res *output.Result) {
	failed := len(res.Errors) > 0
	outcome := func(v string) { res.Fields = append(res.Fields, output.Field{Key: "transaction", Value: v}) }
	if run.limited {
		res.Fields = append(res.Fields, output.Field{Key: "maxRowsAffected", Value: strconv.FormatInt(run.maxRowsAffected, 10)})
	}
	if qr.SessionLost {
		// The server rolls back a transaction whose connection is gone.
		for _, e := range res.Errors {
			if e.Code == output.CodeConnectionFailed {
				e.Hint = "The transaction was not committed, so nothing the script changed was kept: run it again."
			}
		}
		outcome(outcomeRolledBack)
		return
	}
	if qr.Tx == query.TxIdle {
		e := output.NewError(output.CodeSQLError,
			"the script ended the wrapping transaction block, so its changes may be committed",
			"--transaction covers the script's own statements; check the data.")
		res.Errors = append([]*output.Error{e}, res.Errors...)
		outcome(outcomeEndedByScript)
		return
	}
	commit := !failed && run.transaction != tranRollback && qr.Tx == query.TxActive
	if run.limited && res.RowsAffected != nil && *res.RowsAffected > run.maxRowsAffected {
		commit = false
		res.Errors = append(res.Errors, output.NewError(output.CodeBlocked,
			fmt.Sprintf("%d rows affected, over --max-rows-affected %d; the transaction was rolled back", *res.RowsAffected, run.maxRowsAffected),
			"Check the WHERE clause with --transaction rollback, or raise --max-rows-affected if the change is intended."))
	}
	err := sess.EndTransaction(ctx, commit)
	if errors.Is(err, query.ErrCommitUnknown) {
		res.Errors = append(res.Errors, output.NewError(output.CodeConnectionFailed, "could not confirm the commit: "+err.Error(),
			"The transaction was committed whole or rolled back whole: check the data before running the script again."))
		outcome(outcomeUnknown)
		return
	}
	if err != nil {
		code := output.CodeGeneralError
		if _, ok := pgmo.AsPgError(err); ok {
			code = output.CodeSQLError
		}
		verb := "roll back"
		if commit {
			verb = "commit"
		}
		res.Errors = append(res.Errors, output.NewError(code, fmt.Sprintf("could not %s the transaction: %v", verb, err),
			"The session is closed, so the server rolls back what is still open."))
		outcome(outcomeRolledBack)
		return
	}
	if commit {
		outcome(outcomeCommitted)
	} else {
		outcome(outcomeRolledBack)
	}
}

// rowCountTags are the command tags whose count is rows changed: what
// rowsAffected sums. A SELECT's count is rows returned, and CREATE TABLE …
// AS / SELECT INTO report "SELECT n" too, so neither is counted.
var rowCountTags = []string{"INSERT", "UPDATE", "DELETE", "MERGE", "COPY"}

// collect moves qr's messages into res: server errors to Errors, each with
// its SQLSTATE, severity, line, detail and where; notices and command tags
// to Messages. A data-changing statement's tag adds to RowsAffected.
// cancelled drops the executor's own cancel notice and errors: the caller
// reports the cancel or timeout itself.
func collect(res *output.Result, qr *query.Result, cancelled bool) {
	for _, m := range qr.Messages {
		switch {
		case m.Err != nil:
			if cancelled && m.Err.Code == "57014" {
				continue
			}
			res.Errors = append(res.Errors, sqlError(m))
		case m.IsError:
			if !cancelled {
				res.Errors = append(res.Errors, output.NewError(output.CodeGeneralError, m.Text, ""))
			}
		default:
			if n, ok := rowsChanged(m.Tag); ok {
				total := n
				if res.RowsAffected != nil {
					total += *res.RowsAffected
				}
				res.RowsAffected = &total
			}
			res.Messages = append(res.Messages, output.Message{Type: "info", Text: m.Text})
		}
	}
	if qr.SessionLost && !cancelled {
		// The connection broke mid-run: CONNECTION_FAILED, exit 3.
		lost := output.NewError(output.CodeConnectionFailed, query.ErrSessionLost.Error(),
			"Nothing after the failure ran. The statement that was running may have finished, and what the script "+
				"committed before it is kept: if it writes, check the data before running it again.")
		for i, e := range res.Errors {
			if e.Code == output.CodeGeneralError {
				lost.Message += ": " + e.Message
				res.Errors = append(res.Errors[:i], res.Errors[i+1:]...)
				break
			}
		}
		res.Errors = append([]*output.Error{lost}, res.Errors...)
	}
}

// rowsChanged is the row count a command tag reports for a data-changing
// statement ("INSERT 0 5" → 5, "UPDATE 3" → 3); false for any other tag.
func rowsChanged(tag string) (int64, bool) {
	f := strings.Fields(tag)
	if len(f) < 2 {
		return 0, false
	}
	for _, t := range rowCountTags {
		if f[0] == t {
			n, err := strconv.ParseInt(f[len(f)-1], 10, 64)
			return n, err == nil
		}
	}
	return 0, false
}

// sqlError is a server error as the envelope reports it: SQL_ERROR, or
// PERMISSION_DENIED when the server says the role lacks a privilege (42501).
// A missing object stays SQL_ERROR: NOT_FOUND is for what the command line
// names.
func sqlError(m query.Message) *output.Error {
	pe := m.Err
	code, hint := output.CodeSQLError, pe.Hint
	if pgmo.IsPermissionDenied(pe) {
		code = output.CodePermissionDenied
		hint = "The role lacks a privilege the script needs; the classifier is not the boundary, the role's privileges are."
		if pe.Hint != "" {
			hint = pe.Hint + " " + hint
		}
	}
	e := output.NewError(code, pe.Message, hint)
	e.SQL = &output.SQLError{SQLState: pe.Code, Severity: m.Severity(), Line: m.Line, Detail: pe.Detail, Where: pe.Where}
	return e
}

// rowSink is the executor's query.RowSink over the command's output.Sink:
// it names each column's type for the envelope, "" for a user's. The Sink's Row and EndSet
// already have the executor's shape.
type rowSink struct{ *output.Sink }

func (s *rowSink) BeginSet(columns []string, oids []uint32) error {
	types := slicex.Map(oids, query.BuiltinTypeName)
	return s.BeginTypedSet(columns, types, nil)
}

// undefinedObject are the SQLSTATEs of a name the server did not find:
// undefined_table, undefined_column, undefined_function, undefined_object,
// invalid_schema_name. Under query parse and plan estimated nothing runs, so
// an object the script creates earlier is one of them.
var undefinedObject = []string{"42P01", "42703", "42883", "42704", "3F000"}

// hintNothingRan gives the errors of a command that runs nothing (query
// parse, plan estimated) their own hint: a missing name may be one the
// script creates, and sqlError's hint for a permission is about the
// classifier, which these commands do not apply.
func hintNothingRan(res *output.Result, command string) {
	for _, e := range res.Errors {
		if e.SQL == nil {
			continue
		}
		switch {
		case slices.Contains(undefinedObject, e.SQL.SQLState):
			e.Hint = "Nothing runs under " + command + ", so an object the script creates earlier does not exist yet: " +
				"create it first, or check the name."
		case e.Code == output.CodePermissionDenied:
			e.Hint = command + " needs the privileges the statement itself would: the role lacks one."
		}
	}
}

func (d Deps) queryParse(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	script, err := readSQL(inv)
	if err != nil {
		return nil, err
	}
	timeout, err := readTimeout(inv)
	if err != nil {
		return nil, err
	}
	// Nothing runs, so the class is not checked and the profile's ceiling
	// does not apply.
	sc := safety.Classify(script)
	inv.Audit.Class = sc.Class
	cfg, profile, _, err := d.profileCeiling(inv)
	if err != nil {
		return nil, err
	}
	noteTarget(inv, cfg, profile)
	res := &output.Result{}
	c, err := d.connectSession(ctx, inv, cfg, profile, false, res)
	if err != nil {
		return res, err
	}
	defer c.close()

	rctx, cancel := withTimeout(ctx, timeout)
	defer cancel()
	qr := c.sess.Parse(rctx, script)
	collect(res, qr, rctx.Err() != nil)
	if ctx.Err() == nil && errors.Is(rctx.Err(), context.DeadlineExceeded) {
		res.Errors = append([]*output.Error{timeoutError(timeout)}, res.Errors...)
	}
	hintNothingRan(res, "query parse")
	res.Fields = []output.Field{
		{Key: "valid", Value: strconv.FormatBool(len(res.Errors) == 0)},
		{Key: "statementCount", Value: strconv.Itoa(qr.Statements)},
		{Key: "detectedClass", Value: string(sc.Class)},
	}
	return res, nil
}
