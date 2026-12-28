package tui

import (
	"strings"
	"unicode/utf8"

	"github.com/radix29/tuikit/controls/editor"
)

// completion_keywords.go is the keyword half of completion: the words a
// position takes besides names. Each list is short and positional — a
// statement's first word, what follows a FROM item, an expression's
// operators — not the server's whole keyword list, which the highlighter
// (sqledit) already knows. A keyword is inserted upper-cased with a space
// after it, as goSSMS inserts them.

// statementKeywords start a statement.
var statementKeywords = []string{
	"SELECT", "INSERT INTO", "UPDATE", "DELETE FROM", "WITH", "MERGE INTO", "VALUES", "TABLE",
	"CREATE", "ALTER", "DROP", "TRUNCATE", "COMMENT ON", "GRANT", "REVOKE",
	"EXPLAIN", "ANALYZE", "VACUUM", "REINDEX", "CLUSTER", "REPACK", "REFRESH MATERIALIZED VIEW",
	"BEGIN", "START TRANSACTION", "COMMIT", "ROLLBACK", "SAVEPOINT", "SET", "SHOW", "RESET", "CALL", "DO", "COPY",
	"LOCK TABLE", "LISTEN", "NOTIFY",
}

// followRefKeywords follow a complete FROM item.
var followRefKeywords = []string{
	"AS", "JOIN", "INNER JOIN", "LEFT JOIN", "RIGHT JOIN", "FULL JOIN", "CROSS JOIN", "NATURAL JOIN",
	"ON", "USING", "WHERE", "GROUP BY", "HAVING", "WINDOW", "ORDER BY", "LIMIT", "OFFSET",
	"UNION", "UNION ALL", "EXCEPT", "INTERSECT", "FOR UPDATE", "SET", "RETURNING", "TABLESAMPLE",
}

// expressionKeywords are offered beside columns once a prefix is typed.
var expressionKeywords = append(append([]string{}, valueKeywords...),
	"FROM", "WHERE", "GROUP BY", "HAVING", "ORDER BY", "LIMIT", "OFFSET", "RETURNING")

// rowKeywords are offered in a row of a VALUES list.
var rowKeywords = append(append([]string{}, valueKeywords...), "DEFAULT")

// valueKeywords are the words of an expression itself.
var valueKeywords = []string{
	"AND", "OR", "NOT", "IS NULL", "IS NOT NULL", "IS DISTINCT FROM", "IN", "LIKE", "ILIKE",
	"BETWEEN", "EXISTS", "CASE", "WHEN", "THEN", "ELSE", "END", "AS", "DISTINCT", "NULL",
	"TRUE", "FALSE", "CAST", "COALESCE", "NULLIF", "ANY", "ALL", "ASC", "DESC", "NULLS FIRST",
	"NULLS LAST", "FILTER", "OVER", "PARTITION BY",
}

// clauseKeywords are offered where the clause is unknown and a word is being
// typed.
var clauseKeywords = append(append([]string{}, followRefKeywords...),
	"SELECT", "FROM", "INTO", "VALUES", "DEFAULT VALUES", "ON CONFLICT", "DO NOTHING", "DO UPDATE SET", "DO SELECT",
	"FETCH FIRST", "ROWS ONLY", "WITH ORDINALITY", "LATERAL", "ONLY", "IF EXISTS", "IF NOT EXISTS",
	"CASCADE", "RESTRICT", "TABLE", "VIEW", "MATERIALIZED VIEW", "INDEX", "SEQUENCE", "SCHEMA",
	"FUNCTION", "PROCEDURE", "TRIGGER", "TYPE", "DOMAIN", "EXTENSION", "ROLE", "DATABASE",
	"OR REPLACE", "TEMPORARY", "UNLOGGED", "PRIMARY KEY", "REFERENCES", "NOT NULL", "UNIQUE",
	"CHECK", "DEFAULT", "CONSTRAINT", "COLUMN", "ADD", "RENAME TO", "OWNER TO", "SET SCHEMA")

// keywordItems is the words of list starting with prefix (case-insensitive).
// With no prefix a position-defining list (all) offers every word; others
// offer nothing, so an empty popup never opens on keywords alone. A word
// already typed in full is still offered: committing it upper-cases it.
func (c *sqlCompletion) keywordItems(list []string, prefix string, all bool) []editor.CompletionItem {
	if prefix == "" && !all {
		return nil
	}
	// PostgreSQL folds keywords in ASCII only: a prefix with any other rune
	// ("ı", which strings.ToUpper makes I) starts no keyword.
	for i := range len(prefix) {
		if prefix[i] >= utf8.RuneSelf {
			return nil
		}
	}
	up := strings.ToUpper(prefix)
	var items []editor.CompletionItem
	seen := map[string]bool{}
	for _, kw := range list {
		if seen[kw] || !strings.HasPrefix(kw, up) {
			continue
		}
		seen[kw] = true
		items = append(items, editor.CompletionItem{Text: kw, Label: kw, Detail: detailKeyword, AppendSpace: true,
			// With nothing typed ("FROM orders o |") a keyword is Soft: Enter at
			// the end of a line is a line break. A started word commits on Enter
			// even where it could be a new alias ("FROM orders wh"): decisions.md,
			// Enter commits a keyword at an alias position (gossms d6a56a3).
			// A word that ends a statement is Soft once typed in full.
			Soft: prefix == "" || statementFinalWords[kw] && up == kw})
	}
	return items
}
