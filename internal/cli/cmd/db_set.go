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
	"github.com/radix29/pgmo/pgsql"

	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/spec"
)

// db set: gossms's, over ALTER DATABASE. --option takes what Database
// Properties' General and Options pages change, --parameter and --reset what
// its Parameters page does. No --rollback-immediate (ALTER DATABASE has no
// form that ends sessions) and so no --confirm: each change is undone by
// another.

// db set's own options.
const (
	optParameter = "parameter"
	optReset     = "reset"
)

// The --option keys.
const (
	keyOwner            = "OWNER"
	keyTablespace       = "TABLESPACE"
	keyAllowConnections = "ALLOW_CONNECTIONS"
	keyConnectionLimit  = "CONNECTION_LIMIT"
	keyIsTemplate       = "IS_TEMPLATE"
)

const dbSetKeysHint = "Keys: " + keyAllowConnections + ", " + keyConnectionLimit + ", " + keyIsTemplate + ", " +
	keyOwner + ", " + keyTablespace + "."

func dbSetCommand(d Deps) *spec.Command {
	return &spec.Command{
		Path:    []string{"db", "set"},
		Summary: "Change a database's owner, tablespace, connection settings, template flag or parameter defaults",
		Description: "ALTER DATABASE, one statement per --option, --parameter and --reset: the options first, then " +
			"the parameters, then the resets, each in the order given. Needs --allow admin, and ownership of the " +
			"database or a superuser (without: exit 9). --option KEY=VALUE, the key in any case: OWNER a role, " +
			"TABLESPACE a tablespace (both names exact), ALLOW_CONNECTIONS and IS_TEMPLATE ON or OFF, " +
			"CONNECTION_LIMIT -1 (none) or more. --parameter NAME=VALUE stores the default every session of the " +
			"database starts with (ALTER DATABASE … SET), a list parameter's elements comma-separated; --reset " +
			"NAME removes one. A parameter the server does not know is exit 8 (an extension's dotted name is let " +
			"through), one a database cannot set exit 11. The connection's own database takes neither TABLESPACE " +
			"nor ALLOW_CONNECTIONS=OFF (exit 2: add -d postgres). All of this is checked before anything is " +
			"sent. The statements are not one transaction: the first the server refuses stops the run, the ones " +
			"before it stay, and the change set shows them (exit 5). TABLESPACE copies the database's files and " +
			"is refused while other sessions are in it; --timeout bounds the run (exit 6). --dry-run prints the " +
			"statements and a planned_change set (option, current, new); otherwise the change set holds before, " +
			"requested and after, read from pg_database and pg_db_role_setting.",
		Args: []spec.Arg{{Name: "name", Help: "Database name, exactly as stored", Required: true}},
		Options: slices.Concat(ConnectOptions(), writeOptions(), []spec.Option{
			{Name: optOption, Type: spec.TypeRepeat, Help: "KEY=VALUE, such as CONNECTION_LIMIT=20; repeat for more"},
			{Name: optParameter, Type: spec.TypeRepeat, Help: "NAME=VALUE, such as work_mem=64MB; repeat for more"},
			{Name: optReset, Type: spec.TypeRepeat, Help: "A parameter whose stored default is removed; repeat for more"},
			{Name: optTimeout, Type: spec.TypeInt, Default: strconv.Itoa(defaultTimeout),
				Help: "Seconds the changes may take in all; 0 is no limit"},
		}),
		Class: spec.ClassAdmin,
		Run:   d.dbSet,
		Examples: []string{
			"pgms db set appdb --option CONNECTION_LIMIT=50 -p dev --allow admin --dry-run",
			"pgms db set appdb --option OWNER=app -p dev --allow admin",
			"pgms db set appdb --parameter work_mem=64MB --parameter search_path=app,public -p dev --allow admin",
			"pgms db set appdb --reset work_mem -p dev --allow admin",
		},
	}
}

// dbSetChange is one change: an --option's key with its value normalised, or
// a parameter with its value, or its reset.
type dbSetChange struct {
	key, value       string
	parameter, reset bool
}

// label names the change in the change sets.
func (c dbSetChange) label() string { return c.key }

// current is the change's value in db, nil for a parameter it stores none of.
func (c dbSetChange) current(db *pgmo.Database) *string {
	if c.parameter {
		for _, s := range db.Settings {
			if strings.EqualFold(s.Name, c.key) {
				return ptr(s.Value)
			}
		}
		return nil
	}
	switch c.key {
	case keyOwner:
		return ptr(db.Owner)
	case keyTablespace:
		return ptr(db.Tablespace)
	case keyAllowConnections:
		return ptr(onOffOf(db.AllowConnections))
	case keyIsTemplate:
		return ptr(onOffOf(db.IsTemplate))
	}
	return ptr(strconv.Itoa(db.ConnectionLimit))
}

// requested is the value asked for, nil for a reset.
func (c dbSetChange) requested() *string {
	if c.reset {
		return nil
	}
	return ptr(c.value)
}

func onOffOf(b bool) string {
	if b {
		return "ON"
	}
	return "OFF"
}

// apply sends the change.
func (c dbSetChange) apply(ctx context.Context, db *pgmo.Database) error {
	switch {
	case c.reset:
		return db.ResetParameter(ctx, c.key)
	case c.parameter:
		return db.SetParameter(ctx, c.key, pgmo.ParameterSetting{Name: c.key, Value: c.value}.Values()...)
	}
	on := c.value == "ON"
	switch c.key {
	case keyOwner:
		return db.SetOwner(ctx, c.value)
	case keyTablespace:
		return db.SetTablespace(ctx, c.value)
	case keyAllowConnections:
		return db.Alter(ctx, pgmo.DatabaseChanges{AllowConnections: &on})
	case keyIsTemplate:
		return db.Alter(ctx, pgmo.DatabaseChanges{IsTemplate: &on})
	}
	n, _ := strconv.Atoi(c.value)
	return db.Alter(ctx, pgmo.DatabaseChanges{ConnectionLimit: &n})
}

// parseDBOption is one --option, its value checked against its key.
func parseDBOption(raw string) (dbSetChange, error) {
	k, v, ok := strings.Cut(raw, "=")
	c := dbSetChange{key: strings.ToUpper(strings.TrimSpace(k)), value: v}
	if !ok || c.key == "" || v == "" {
		return c, usageError(fmt.Sprintf("--option %q is not KEY=VALUE", raw), "For example --option IS_TEMPLATE=ON.")
	}
	switch c.key {
	case keyOwner, keyTablespace:
		// A name, taken as given.
	case keyAllowConnections, keyIsTemplate:
		if c.value = strings.ToUpper(strings.TrimSpace(v)); c.value != "ON" && c.value != "OFF" {
			return c, usageError(fmt.Sprintf("--option %s: %s takes ON or OFF", raw, c.key), "")
		}
	case keyConnectionLimit:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < -1 || n > math.MaxInt32 {
			return c, usageError(fmt.Sprintf("--option %s: a connection limit is -1 (none) or more", raw), "")
		}
		c.value = strconv.Itoa(n)
	default:
		return c, usageError(fmt.Sprintf("--option %s: db set has no key %s", raw, c.key), dbSetKeysHint)
	}
	return c, nil
}

// parseDBSet is db set's changes in the order they run, checked before
// connecting. A parameter's name is checked once connected.
func parseDBSet(inv *spec.Invocation) ([]dbSetChange, error) {
	var out []dbSetChange
	add := func(c dbSetChange) error {
		if slices.ContainsFunc(out, func(o dbSetChange) bool {
			return o.parameter == c.parameter && strings.EqualFold(o.key, c.key)
		}) {
			return usageError(c.key+" is given twice", "Give each option and parameter once.")
		}
		out = append(out, c)
		return nil
	}
	values := func(name string) []string {
		v, _ := inv.Values[name].([]string)
		return v
	}
	for _, raw := range values(optOption) {
		c, err := parseDBOption(raw)
		if err != nil {
			return nil, err
		}
		if err := add(c); err != nil {
			return nil, err
		}
	}
	for _, raw := range values(optParameter) {
		k, v, ok := strings.Cut(raw, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return nil, usageError(fmt.Sprintf("--parameter %q is not NAME=VALUE", raw), "--reset NAME removes a default.")
		}
		if err := add(dbSetChange{key: k, value: v, parameter: true}); err != nil {
			return nil, err
		}
	}
	for _, name := range values(optReset) {
		if name = strings.TrimSpace(name); name == "" {
			return nil, usageError("--reset: empty", "")
		}
		if err := add(dbSetChange{key: name, parameter: true, reset: true}); err != nil {
			return nil, err
		}
	}
	if len(out) == 0 {
		return nil, usageError("db set: give at least one --option, --parameter or --reset", dbSetKeysHint)
	}
	return out, nil
}

// unlistedParameters are the parameters a database can store a default for that
// pg_settings leaves out.
var unlistedParameters = []string{"role", "session_authorization"}

// checkParameters gives each parameter change its canonical name and refuses
// one the server does not know or a database cannot set. Two the server does not
// list are left to it: a dotted name, an extension's not yet loaded, and
// unlistedParameters'.
func checkParameters(ctx context.Context, srv *pgmo.Server, changes []dbSetChange) error {
	for i := range changes {
		c := &changes[i]
		if !c.parameter {
			continue
		}
		st, err := srv.SettingByName(ctx, c.key)
		switch {
		case errors.Is(err, pgmo.ErrNotFound):
			// A reset of one is let through too: a default may be stored
			// for an extension since dropped.
			if strings.Contains(c.key, ".") {
				continue
			}
			if name := strings.ToLower(c.key); slices.Contains(unlistedParameters, name) {
				c.key = name
				continue
			}
			return unknownSetting(ctx, srv, c.key)
		case err != nil:
			return readError(err)
		}
		c.key = st.Name
		switch st.Context {
		case pgmo.ContextInternal, pgmo.ContextPostmaster, pgmo.ContextSighup:
			return output.NewError(output.CodeUnsupported,
				fmt.Sprintf("%s cannot be set for a database (context %s)", st.Name, st.Context),
				"server config set changes it for the cluster.")
		}
	}
	return nil
}

func (d Deps) dbSet(ctx context.Context, inv *spec.Invocation) (*output.Result, error) {
	changes, err := parseDBSet(inv)
	if err != nil {
		return nil, err
	}
	timeout, err := readTimeout(inv)
	if err != nil {
		return nil, err
	}
	res := &output.Result{}
	sc, err := d.connectGated(ctx, inv, res)
	if err != nil {
		return res, err
	}
	defer sc.Close()
	srv := sc.Server

	current := srv.CurrentDatabase()
	db, err := namedDatabase(ctx, srv, inv.Args[0], res)
	if err != nil {
		return res, err
	}
	if db.Name == current && slices.ContainsFunc(changes, func(c dbSetChange) bool {
		return !c.parameter && (c.key == keyTablespace || c.key == keyAllowConnections && c.value == "OFF")
	}) {
		return res, ownDatabase(db.Name)
	}
	if err := checkParameters(ctx, srv, changes); err != nil {
		return res, err
	}
	// The values before, read now: a pgmo setter updates db's own fields as
	// it succeeds.
	was := slicex.Map(changes, func(c dbSetChange) *string { return c.current(db) })

	done := 0 // changes applied
	apply := func(ctx context.Context) error {
		for _, c := range changes {
			if err := c.apply(ctx, db); err != nil {
				return err
			}
			done++
		}
		return nil
	}
	column := func(name string, nullable bool) output.Column {
		return output.Column{Name: name, Type: "text", Nullable: nullable}
	}
	if dryRun(inv) {
		set := output.Set{Name: "planned_change", Columns: []output.Column{
			column("option", false), column("current", true), column("new", true)}}
		for i, c := range changes {
			set.Rows = append(set.Rows, []*string{ptr(c.label()), was[i], c.requested()})
		}
		set.TotalRowCount = len(set.Rows)
		res.Sets = []output.Set{set}
		return res, applyWrite(ctx, inv, res, apply)
	}

	tctx, cancel := withTimeout(ctx, timeout)
	werr := applyWrite(tctx, inv, res, apply)
	timedOut := tctx.Err() == context.DeadlineExceeded
	cancel()
	if werr != nil {
		werr = dbSetError(werr, changes[done], timedOut, timeout)
	}

	// A failure stops the run after the changes before it took, so the
	// state is read again either way.
	now, err := srv.DatabaseByName(ctx, db.Name)
	if err != nil {
		if werr != nil {
			return res, werr
		}
		e := readError(err)
		e.Message = "the change ran, but the database could not be read back: " + e.Message
		return res, e
	}
	set := output.Set{Name: "change", Columns: []output.Column{
		column("option", false), column("before", true), column("requested", true), column("after", true)}}
	for i, c := range changes {
		set.Rows = append(set.Rows, []*string{ptr(c.label()), was[i], c.requested(), c.current(now)})
	}
	set.TotalRowCount = len(set.Rows)
	res.Sets = []output.Set{set}
	if werr != nil && done+1 < len(changes) {
		skipped := slicex.Map(changes[done+1:], func(c dbSetChange) string { return c.label() })
		res.Warnings = append(res.Warnings, fmt.Sprintf("Not attempted after %s failed: %s.",
			changes[done].label(), strings.Join(skipped, ", ")))
	}
	if done > 0 && slices.ContainsFunc(changes[:done], func(c dbSetChange) bool { return c.parameter }) {
		res.Warnings = append(res.Warnings, "Parameter defaults are taken by sessions of "+
			pgsql.QuoteIdent(db.Name)+" started from now on.")
	}
	return res, werr
}

// dbSetError is werr, the failure of c, with what db set knows of it: a run
// cut by --timeout is TIMEOUT, and a database in use is BLOCKED.
func dbSetError(werr error, c dbSetChange, timedOut bool, timeout time.Duration) error {
	if timedOut {
		return output.NewError(output.CodeTimeout,
			fmt.Sprintf("%s ran longer than --timeout %d s and was cancelled", c.label(), int(timeout/time.Second)),
			"Raise --timeout (0 is no limit).")
	}
	if e, ok := errors.AsType[*output.Error](werr); ok && e.SQL != nil && e.SQL.SQLState == objectInUse {
		e.Code = output.CodeBlocked
		e.Hint = "Other sessions are in the database: end them (monitor sessions, monitor kill), then run it again."
	}
	return werr
}
