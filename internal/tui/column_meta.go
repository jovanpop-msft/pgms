package tui

import (
	"strconv"

	"github.com/radix29/pgmo/pgsql"
	"github.com/radix29/pgms/internal/query"
)

// toggleOutputColumnMeta flips Query > Output Column Metadata (the toolbar's
// Meta), which lists each result set's columns and their types in Messages.
// It applies to the next execution; results on screen are not re-rendered.
func (a *App) toggleOutputColumnMeta() {
	a.metaEnabled = !a.metaEnabled
	a.setStatus("Show Output Column Metadata: " + toggleStateWord(a.metaEnabled))
}

// columnMetaMessages renders the "Output Column Metadata" block appended to
// Messages when the Meta toggle is on (App.metaEnabled): one "Result N"
// heading per result set, then one line per column naming its type.
//
//	Result 1
//	id int4
//	price numeric(10,2)
//	"Full name" text
//
//	Result 2
//	"?column?" app.mood
//
// Names are quoted where SQL needs it, so one with a space or a capital reads
// as one identifier and can be pasted into a query. PostgreSQL names every
// column ("?column?" for a bare expression), so gossms's fallback to the
// column's position is not needed.
//
// Returns nil when there are no result sets, so a script that only ran DML
// gets no empty block.
func columnMetaMessages(sets []query.ResultSet) []query.Message {
	if len(sets) == 0 {
		return nil
	}
	msgs := make([]query.Message, 0, len(sets)*3)
	for i, rs := range sets {
		if i > 0 {
			msgs = append(msgs, query.Message{})
		}
		msgs = append(msgs, query.Message{Text: "Result " + strconv.Itoa(i+1)})
		for c, name := range rs.Columns {
			line := pgsql.QuoteIdent(name)
			// "" is a user type whose name could not be read (a
			// failed transaction, a lost session): the column's name alone.
			if c < len(rs.ColumnTypes) && rs.ColumnTypes[c] != "" {
				line += " " + rs.ColumnTypes[c]
			}
			msgs = append(msgs, query.Message{Text: line})
		}
	}
	return msgs
}
