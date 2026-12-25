package safety

import (
	"strings"

	"github.com/radix29/pgms/internal/cli/spec"
)

// funcClass is what a call of schema.name may do: its class, the flag it
// sets, and why when it is above read. pg_cron's, in schema cron, are admin,
// as the job commands. Any other schema than pg_catalog, or a quoted name (a
// built-in's name is lower case and never needs quoting), is the user's own
// function.
func funcClass(schema, name string, quoted bool) (spec.Class, Flag, string) {
	builtin := !quoted && (schema == "" || schema == "pg_catalog")
	switch {
	case schema == "cron":
		return spec.ClassAdmin, FlagExec, "manages pg_cron's jobs"
	case builtin && stableFuncs[name]:
		return spec.ClassRead, 0, ""
	case builtin && (readVolatile[name] || hasPrefix(name, readVolatilePrefixes)):
		return spec.ClassRead, 0, ""
	case builtin && sequenceFuncs[name]:
		return spec.ClassWrite, FlagSequence, "advances a sequence"
	case builtin && writeFuncs[name]:
		if strings.HasPrefix(name, "lo") { // a large object's
			return spec.ClassWrite, FlagUncounted, "changes data"
		}
		return spec.ClassWrite, 0, "changes data"
	case adminFuncs[name] || hasPrefix(name, adminPrefixes):
		return spec.ClassAdmin, 0, "is administration"
	case dynamicFuncs[name]:
		return spec.ClassWrite, FlagDynamic, "runs SQL the classifier cannot see"
	}
	return spec.ClassWrite, FlagExec, "is not a built-in read function; its body is unseen"
}

func hasPrefix(name string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}
