package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/radix29/gokit/slicex"
	"github.com/radix29/pgmo"
	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/db"
	"github.com/radix29/tuikit/propsheet"
)

// new_object_pages.go holds what the New dialogs (P8.7b) share besides their
// shell: the typed name and its checks, the Owner picker, and the Privileges
// and Comment pages, which run after the CREATE against the typed name.

// maxIdentifierBytes is the longest name PostgreSQL keeps (NAMEDATALEN - 1):
// a longer one is truncated with a notice, and the object would be listed
// under a name nobody typed.
const maxIdentifierBytes = 63

// newNameNote is the note under every New dialog's name row: the name is
// typed as SQL writes one, as Rename's is.
const newNameNote = "Type the name as SQL would: bare is lowered (Sales is sales), \"Quoted\" keeps its case."

// newNameRow is a New dialog's name row.
func newNameRow(label string) *propsheet.TextRow { return propsheet.Text(label, "", 30) }

// typedName is the name row's text as the server stores it (pgsql.FoldIdent,
// docs/decisions.md § Names match exactly).
func typedName(row *propsheet.TextRow) string { return pgsql.FoldIdent(row.Value()) }

// checkNewName refuses a name the CREATE would be refused for or would
// mangle: none, too long, or taken. what is the object's noun in lower case;
// exists reports whether the name is already in use where it would go, and in
// how it says where ("in database x"), "" for cluster-wide.
func checkNewName(what, name string, exists func(string) bool, in string) error {
	switch {
	case name == "":
		return fmt.Errorf("%s name is required", what)
	case len(name) > maxIdentifierBytes:
		return fmt.Errorf("%s name is %d bytes; PostgreSQL keeps %d", what, len(name), maxIdentifierBytes)
	case strings.ContainsRune(name, 0):
		return errors.New("a name cannot hold a NUL character")
	case exists != nil && exists(name):
		if in != "" {
			in = " " + in
		}
		article := "a"
		if strings.ContainsRune("aeiou", rune(what[0])) {
			article = "an"
		}
		return fmt.Errorf("%s %s named %s already exists%s", article, what, pgsql.QuoteIdent(name), in)
	}
	return nil
}

// nameSet is the existing names a New dialog checks the typed one against,
// exactly as stored: PostgreSQL's names are case-sensitive once folded.
type nameSet map[string]bool

// namesOf is a nameSet of every item's name.
func namesOf[T any](items []T, name func(T) string) nameSet {
	s := make(nameSet, len(items))
	for _, it := range items {
		s[name(it)] = true
	}
	return s
}

func (s nameSet) has(name string) bool { return s[name] }

// connectedRoleItem is the Owner picker's "leave the clause off" entry: the
// server then makes the connected role the owner.
const connectedRoleItem = "(connected role)"

// ownerPicker is a New dialog's Owner row: the connected role, then every
// role but the predefined ones, which own nothing.
func ownerPicker(roles []*pgmo.Role) *propsheet.SelectRow {
	items := []string{connectedRoleItem}
	for _, r := range roles {
		if !r.IsPredefined() {
			items = append(items, r.Name)
		}
	}
	return propsheet.Select("Owner", items, 0)
}

// pickedOwner is the Owner row's role, "" for the connected role.
func pickedOwner(row *propsheet.SelectRow) string {
	if v := row.Value(); v != connectedRoleItem {
		return v
	}
	return ""
}

// ownerNote is the note under an Owner row: naming another role is the
// server's to refuse unless the connected role may become it.
const ownerNote = "Naming another role as the owner takes membership in it (from PostgreSQL 16, with its SET option)."

// newPrivilegesForm is a New dialog's Privileges page for an object of kind:
// the Properties page's editor over what a new object's ACL holds besides the
// owner's — PUBLIC's defaults (CONNECT and TEMPORARY on a database…), so that
// unticking one is a REVOKE — every change made once the object exists. apply
// issues one change on the created object, reaching it by the typed name
// through a Ref, so Script Changes reads nothing.
func newPrivilegesForm(roles []*pgmo.Role, kind pgmo.SecurableKind,
	apply func(ctx context.Context, c pgmo.PrivilegeChange) error) (*propsheet.Form, propApply) {
	return newPrivilegesFormOf(roles, kind, kind.Privileges(), apply)
}

// newRelationPrivilegesForm is newPrivilegesForm for a table, view or
// materialized view on sc: GRANT's privileges as the server takes them
// (tablePrivilegeCatalog, MAINTAIN from 17).
func newRelationPrivilegesForm(sc *db.ServerConn, roles []*pgmo.Role,
	apply func(ctx context.Context, c pgmo.PrivilegeChange) error) (*propsheet.Form, propApply) {
	return newPrivilegesFormOf(roles, pgmo.SecurableTable, tablePrivilegeCatalog(sc), apply)
}

// newPrivilegesFormOf is newPrivilegesForm offering catalog's privileges.
func newPrivilegesFormOf(roles []*pgmo.Role, kind pgmo.SecurableKind, catalog []pgmo.Privilege,
	apply func(ctx context.Context, c pgmo.PrivilegeChange) error) (*propsheet.Form, propApply) {
	grants := slicex.Map(kind.PublicDefaults(), func(p pgmo.Privilege) pgmo.PrivilegeGrant { return pgmo.PrivilegeGrant{Privilege: p} })
	f, pageApply := buildPrivilegesForm(roles, catalog, grants, false, apply)
	f.Prepend(propsheet.Note("The owner holds every privilege from the start; PUBLIC what every new object of this kind grants it. " +
		"The changes made here are granted and revoked once the object exists."))
	return f, pageApply
}

// newCommentForm is a New dialog's Comment page: COMMENT ON once the object
// exists, nothing when left empty.
func newCommentForm(set func(ctx context.Context, text string) error) (*propsheet.Form, propApply) {
	return commentForm("", set)
}
