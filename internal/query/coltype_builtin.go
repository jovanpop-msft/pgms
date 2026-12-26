package query

import (
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"
)

// builtinTypes is pgx's names of the built-in types.
var builtinTypes = pgtype.NewMap()

// moreBuiltinTypes are pg_type's names of the built-in types pgx's map leaves
// out. A built-in type's OID is fixed for good; the list is the same on pg15 to
// pg18 (checked against each).
var moreBuiltinTypes = map[uint32]string{
	22:   "int2vector",
	24:   "regproc",
	30:   "oidvector",
	32:   "pg_ddl_command",
	194:  "pg_node_tree",
	210:  "_pg_type",
	269:  "table_am_handler",
	270:  "_pg_attribute",
	272:  "_pg_proc",
	273:  "_pg_class",
	325:  "index_am_handler",
	775:  "_macaddr8",
	790:  "money",
	791:  "_money",
	1006: "_int2vector",
	1008: "_regproc",
	1013: "_oidvector",
	1263: "_cstring",
	1266: "timetz",
	1270: "_timetz",
	1790: "refcursor",
	2201: "_refcursor",
	2202: "regprocedure",
	2203: "regoper",
	2204: "regoperator",
	2205: "regclass",
	2206: "regtype",
	2207: "_regprocedure",
	2208: "_regoper",
	2209: "_regoperator",
	2210: "_regclass",
	2211: "_regtype",
	2275: "cstring",
	2276: "any",
	2277: "anyarray",
	2278: "void",
	2279: "trigger",
	2280: "language_handler",
	2281: "internal",
	2283: "anyelement",
	2776: "anynonarray",
	2949: "_txid_snapshot",
	2970: "txid_snapshot",
	3115: "fdw_handler",
	3220: "pg_lsn",
	3221: "_pg_lsn",
	3310: "tsm_handler",
	3361: "pg_ndistinct",
	3402: "pg_dependencies",
	3500: "anyenum",
	3615: "tsquery",
	3642: "gtsvector",
	3644: "_gtsvector",
	3645: "_tsquery",
	3734: "regconfig",
	3735: "_regconfig",
	3769: "regdictionary",
	3770: "_regdictionary",
	3831: "anyrange",
	3838: "event_trigger",
	4089: "regnamespace",
	4090: "_regnamespace",
	4096: "regrole",
	4097: "_regrole",
	4191: "regcollation",
	4192: "_regcollation",
	4537: "anymultirange",
	4538: "anycompatiblemultirange",
	4600: "pg_brin_bloom_summary",
	4601: "pg_brin_minmax_multi_summary",
	5017: "pg_mcv_list",
	5038: "pg_snapshot",
	5039: "_pg_snapshot",
	5077: "anycompatible",
	5078: "anycompatiblearray",
	5079: "anycompatiblenonarray",
	5080: "anycompatiblerange",
	6150: "_int4multirange",
	6151: "_nummultirange",
	6152: "_tsmultirange",
	6153: "_tstzmultirange",
	6155: "_datemultirange",
	6157: "_int8multirange",
}

// BuiltinTypeName is the name of the built-in type oid as pg_type spells it
// (int4, timetz, _text), "" for a type a user or an extension created.
func BuiltinTypeName(oid uint32) string {
	if t, ok := builtinTypes.TypeForOID(oid); ok {
		return t.Name
	}
	return moreBuiltinTypes[oid]
}

// builtinModifier is modifier mod of the built-in type oid, or of an array of
// it, as it follows the type's name: "(10,2)", "(50)", " year to month"; ""
// for none. It is each type's typmodout, but for the " with time zone" the
// timetz and timestamptz names already say. Decoded here, so that no query is
// sent for a varchar(50).
func builtinModifier(oid uint32, mod int32) string {
	if mod < 0 {
		return ""
	}
	const header = 4 // VARHDRSZ, which these two count in
	switch oid {
	case pgtype.BPCharOID, pgtype.BPCharArrayOID, pgtype.VarcharOID, pgtype.VarcharArrayOID:
		if mod > header {
			return fmt.Sprintf("(%d)", mod-header)
		}
	case pgtype.NumericOID, pgtype.NumericArrayOID:
		if mod >= header {
			mod -= header
			// The scale is 11 bits, signed.
			return fmt.Sprintf("(%d,%d)", mod>>16&0xffff, (mod&0x7ff^0x400)-0x400)
		}
	case pgtype.BitOID, pgtype.BitArrayOID, pgtype.VarbitOID, pgtype.VarbitArrayOID,
		pgtype.TimeOID, pgtype.TimeArrayOID, pgtype.TimetzOID, pgtype.TimetzArrayOID,
		pgtype.TimestampOID, pgtype.TimestampArrayOID, pgtype.TimestamptzOID, pgtype.TimestamptzArrayOID:
		return fmt.Sprintf("(%d)", mod)
	case pgtype.IntervalOID, pgtype.IntervalArrayOID:
		fields := intervalFields[mod>>16&0x7fff]
		if precision := mod & 0xffff; precision != 0xffff {
			fields += fmt.Sprintf("(%d)", precision)
		}
		return fields
	}
	return ""
}

// intervalFields are the field sets an interval can be limited to, by the
// mask in its modifier (PostgreSQL's INTERVAL_MASK); every field is none.
var intervalFields = map[int32]string{
	1 << 2:                       " year",
	1 << 1:                       " month",
	1 << 3:                       " day",
	1 << 10:                      " hour",
	1 << 11:                      " minute",
	1 << 12:                      " second",
	1<<2 | 1<<1:                  " year to month",
	1<<3 | 1<<10:                 " day to hour",
	1<<3 | 1<<10 | 1<<11:         " day to minute",
	1<<3 | 1<<10 | 1<<11 | 1<<12: " day to second",
	1<<10 | 1<<11:                " hour to minute",
	1<<10 | 1<<11 | 1<<12:        " hour to second",
	1<<11 | 1<<12:                " minute to second",
}
