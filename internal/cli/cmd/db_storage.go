package cmd

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/cli/output"
	"github.com/radix29/pgms/internal/cli/spec"
)

// db_storage.go is what the db commands that read inside a database share:
// --unit, <name> or --all, and whether the role can connect to read. Ported
// from gossms's db_storage.go; its file and volume warnings have no
// PostgreSQL counterpart.

// The storage commands' options.
const (
	optAll    = "all"
	optUnit   = "unit"
	optSchema = "schema"
	optSortBy = "sort-by"
)

// --- --unit -----------------------------------------------------------------

// sizeUnit is --unit: the unit of the size columns, which their names end in.
type sizeUnit string

const (
	unitKB sizeUnit = "kb"
	unitMB sizeUnit = "mb"
	unitGB sizeUnit = "gb"
)

// unitOption is --unit. The enum is lower-case, as every enum the parser
// takes.
func unitOption() spec.Option {
	return spec.Option{Name: optUnit, Type: spec.TypeEnum, Enum: []string{string(unitKB), string(unitMB), string(unitGB)},
		Default: string(unitMB), Help: "Unit of the size columns, which their names end in: kb as integers, mb and gb with two decimals"}
}

// unitOf is inv's --unit.
func unitOf(inv *spec.Invocation) sizeUnit {
	return sizeUnit(inv.Values[optUnit].(string))
}

// column is a size column named base_<u>: int8 in KB, numeric otherwise — a
// string in JSON, as db list's size_mb.
func (u sizeUnit) column(base string, nullable bool) output.Column {
	typ := "numeric"
	if u == unitKB {
		typ = "int8"
	}
	return output.Column{Name: base + "_" + string(u), Type: typ, Nullable: nullable}
}

// text is n bytes in u. A relation's files are whole 8 kB pages, so KB is
// exact for them; a size that is not is rounded down.
func (u sizeUnit) text(n int64) string {
	switch u {
	case unitKB:
		return strconv.FormatInt(n/1024, 10)
	case unitGB:
		return strconv.FormatFloat(float64(n)/(1024*1024*1024), 'f', 2, 64)
	}
	return bytesMB(n)
}

// cell is n bytes in u as a cell.
func (u sizeUnit) cell(n int64) *string { return ptr(u.text(n)) }

// --- <name> or --all ----------------------------------------------------------

// allOption is --all: every database instead of the named one.
func allOption() spec.Option {
	return spec.Option{Name: optAll, Type: spec.TypeBool, Help: "Every database the role can connect to instead of <name>"}
}

// nameOrAll is inv's database argument or --all, exactly one of which a
// storage command takes: neither or both is a usage error naming both.
func nameOrAll(inv *spec.Invocation) (name string, all bool, err error) {
	all = inv.Values[optAll].(bool)
	if len(inv.Args) > 0 {
		name = inv.Args[0]
	}
	switch {
	case name == "" && !all:
		return "", false, usageError(fmt.Sprintf("%s: give a database <name> or --all", inv.Command.Name()),
			"Name one database, or pass --all for every database.")
	case name != "" && all:
		return "", false, usageError(fmt.Sprintf("%s: give a database <name> or --all, not both", inv.Command.Name()),
			"Drop <name> to report on every database, or --all to report on one.")
	}
	return name, all, nil
}

// --- Which databases can be read ----------------------------------------------

// storageDB is a database a storage command reports on, and whether the reads
// that run inside it (Database.SpaceByKind, TableSizes) can: PostgreSQL has
// no USE, so each connects to the database itself.
type storageDB struct {
	DB *pgmo.Database
	// Unreadable is why those reads cannot run, "" when they can (or when
	// it is not known: the connection then answers).
	Unreadable string
	// Denied marks an Unreadable that is the role's missing CONNECT rather
	// than the database's own setting.
	Denied bool
	// Known is the role's privileges having been read for the database.
	Known bool
}

// storageDBOf is d's readability from privs (Server.DatabasePrivileges; nil
// when unread, which leaves the connection to answer). The database's own
// settings are checked first: nobody connects to an invalid database or to
// one that does not allow connections, superusers included.
func storageDBOf(d *pgmo.Database, privs map[string]pgmo.DatabasePrivileges) storageDB {
	t := storageDB{DB: d}
	p, known := privs[d.Name]
	t.Known = known
	switch {
	case d.IsInvalid():
		t.Unreadable = "it is invalid (an interrupted DROP DATABASE); it can only be dropped"
	case !d.AllowConnections:
		t.Unreadable = "it does not allow connections (ALLOW_CONNECTIONS false)"
	case known && !p.Connect:
		t.Unreadable, t.Denied = "the role lacks CONNECT on it", true
	}
	return t
}

// unreadableWarning is the warning for t under --all: what was not read, and
// why.
func (t storageDB) unreadableWarning(what string) string {
	return fmt.Sprintf("%s: %s not read: %s.", pgsql.QuoteIdent(t.DB.Name), what, t.Unreadable)
}

// unreadableError is the error for a named t whose figures cannot be read:
// PERMISSION_DENIED (exit 9) for a missing CONNECT, NOT_FOUND (exit 8) for
// a database nobody can connect to, as gossms's for a database not ONLINE.
func (t storageDB) unreadableError() *output.Error {
	msg := fmt.Sprintf("database %s cannot be read: %s", pgsql.QuoteIdent(t.DB.Name), t.Unreadable)
	if t.Denied {
		return output.NewError(output.CodePermissionDenied, msg,
			"Use a role that holds CONNECT on the database, or have it granted.")
	}
	return output.NewError(output.CodeNotFound, msg,
		"Run `pgms db list --include-templates` for its connection settings.")
}

// storageDatabase is the database name names, with its readability. Not on
// the server is NOT_FOUND.
func storageDatabase(ctx context.Context, srv *pgmo.Server, name string, res *output.Result) (storageDB, error) {
	d, err := namedDatabase(ctx, srv, name, res)
	if err != nil {
		return storageDB{}, err
	}
	return storageDBOf(d, databasePrivileges(ctx, srv, res)), nil
}

// namedDatabase is the database name names — matched exactly, as --database
// and libpq match it — res's header naming it. Not on the server is
// NOT_FOUND.
func namedDatabase(ctx context.Context, srv *pgmo.Server, name string, res *output.Result) (*pgmo.Database, error) {
	d, err := srv.DatabaseByName(ctx, name)
	if errors.Is(err, pgmo.ErrNotFound) {
		return nil, output.NewError(output.CodeNotFound, fmt.Sprintf("no database %s on the server", pgsql.QuoteIdent(name)),
			"Run `pgms db list --include-templates` for the databases. The name is matched exactly, case included.")
	}
	if err != nil {
		return nil, readError(err)
	}
	res.Database = d.Name
	return d, nil
}

// storageDatabases is --all's databases, templates included, by name, each
// with its readability.
func storageDatabases(ctx context.Context, srv *pgmo.Server, res *output.Result) ([]storageDB, error) {
	dbs, err := srv.Databases(ctx, pgmo.ObjectFilter{})
	if err != nil {
		return nil, readError(err)
	}
	privs := databasePrivileges(ctx, srv, res)
	return slicex.Map(dbs, func(d *pgmo.Database) storageDB { return storageDBOf(d, privs) }), nil
}
